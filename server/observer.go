package server

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/uponusolutions/deltasmtp"
)

var (
	// ErrConnectionLimit is why a connection is refused if the server has
	// WithMaxConnections connections, see Observer.ConnRefused.
	ErrConnectionLimit = errors.New("smtp: too many connections")
	// ErrConnectionLimitPerIP is why a connection is refused if its IP address
	// has WithMaxConnectionsPerIP connections, see Observer.ConnRefused.
	ErrConnectionLimitPerIP = errors.New("smtp: too many connections from the IP address")
	// ErrLimitExceeded is matched (errors.Is) by why a session ends after the
	// client exceeded a limit: the message size (WithMaxMessageBytes), the
	// transactions (WithMaxTransactions) or the errors (WithMaxErrors). See
	// Session.Close, Observer.ConnEnd and Observer.MessageEnd.
	ErrLimitExceeded = errors.New("smtp: limit exceeded")
	// ErrPanic is why a session ends after a panic (e.g. of the backend) was
	// recovered, see Session.Close, Observer.ConnEnd and Observer.MessageEnd.
	ErrPanic = errors.New("recovered from panic inside handleConn")
	// ErrTLSHandshake is matched (errors.Is) by why a session ends after a
	// failed TLS handshake, of implicit TLS or STARTTLS. The error wraps the
	// one of crypto/tls, e.g. a timeout or an unsupported protocol version.
	ErrTLSHandshake = errors.New("smtp: TLS handshake failed")
)

// Observer observes the connections, messages and rejections of a server, e.g.
// for tracing and metrics (module github.com/uponusolutions/deltasmtp/otelsmtp
// implements it with OpenTelemetry). See WithObserver.
//
// The methods are called on the goroutine of the connection, those of different
// connections concurrently. They must not keep c or env beyond the call, nor
// call methods of c that read or write the connection.
//
// Methods may be added to Observer: embed NopObserver in an implementation, it
// keeps compiling and ignores the new ones.
type Observer interface {
	// ConnStart is called for every admitted connection, before the TLS handshake
	// of implicit TLS. The returned context is used for the connection: it is
	// passed to Backend.NewSession and to ConnEnd.
	ConnStart(ctx context.Context, c *Conn) context.Context
	// ConnRefused is called instead of ConnStart for a connection that isn't
	// admitted, after it was closed. err is why: ErrConnectionLimit,
	// ErrConnectionLimitPerIP (both replied with 421) or ErrServerClosed (the
	// server is closing, no reply).
	ConnRefused(ctx context.Context, c *Conn, err error)
	// ConnEnd is called once the connection of ConnStart is closed, after
	// Session.Close, with the context ConnStart returned. err is why the
	// session ended (see Session.Close), nil for a regular end (e.g. QUIT).
	ConnEnd(ctx context.Context, c *Conn, err error)

	// MessageStart is called before Session.Data with the context of the session
	// and the envelope of the message. The returned context is passed to
	// Session.Data and MessageEnd.
	MessageStart(ctx context.Context, c *Conn, env *Envelope) context.Context
	// MessageEnd is called once the message of MessageStart is received and the
	// transaction ended: an accepted message after its reply was written, a
	// rejected one before the reply (see Rejected). It is also called if
	// Session.Data panics, before the panic ends the session. size is the size
	// of the message read (without dot stuffing). transfer is the time from
	// MessageStart until Session.Data read the end of the message, 0 if it
	// didn't: size divided by transfer is the rate the client sent the message
	// with (and the backend read it). err is
	//   - nil if the message was accepted,
	//   - a *deltasmtp.StatusError if it was rejected,
	//   - deltasmtp.ErrBDATReset or deltasmtp.ErrBDATQuit if the client sent RSET
	//     or QUIT instead of the next BDAT chunk,
	//   - ErrPanic if Session.Data panicked,
	//   - otherwise why the session ends (e.g. matching ErrLimitExceeded for a
	//     message too large).
	MessageEnd(ctx context.Context, c *Conn, size int64, transfer time.Duration, err error)

	// Rejected is called with the context of the session for every negative
	// reply: a rejected command, and the last reply before the server closes the
	// connection (e.g. after a message too large, too many errors, a timeout or
	// a panic). cmd is the upper case command as sent by the client, any string,
	// "" if there was none or it isn't known (e.g. a timeout waiting for a
	// command, a line that isn't a command, the reply to a panic).
	Rejected(ctx context.Context, c *Conn, cmd string, reply *deltasmtp.StatusError)
}

// NopObserver is an Observer that observes nothing. Embed it in an
// implementation of Observer: it implements the methods not overridden, also
// those added to Observer later.
type NopObserver struct{}

var _ Observer = NopObserver{}

// ConnStart returns ctx.
func (NopObserver) ConnStart(ctx context.Context, _ *Conn) context.Context { return ctx }

// ConnRefused does nothing.
func (NopObserver) ConnRefused(context.Context, *Conn, error) {}

// ConnEnd does nothing.
func (NopObserver) ConnEnd(context.Context, *Conn, error) {}

// MessageStart returns ctx.
func (NopObserver) MessageStart(ctx context.Context, _ *Conn, _ *Envelope) context.Context {
	return ctx
}

// MessageEnd does nothing.
func (NopObserver) MessageEnd(context.Context, *Conn, int64, time.Duration, error) {}

// Rejected does nothing.
func (NopObserver) Rejected(context.Context, *Conn, string, *deltasmtp.StatusError) {}

// WithObserver sets the observer of the connections, messages and rejections,
// see Observer. Defaults to nil: nothing is observed, without any cost.
func WithObserver(observer Observer) Option {
	return func(s *Server) {
		s.observer = observer
	}
}

// messageTimer measures the transfer of a message for Observer.MessageEnd: it
// wraps the reader passed to Session.Data and notes when it returns io.EOF. A
// connection allocates it once for all its messages, and only with an observer.
type messageTimer struct {
	c     *Conn
	r     io.Reader
	start time.Time
	end   time.Time        // zero until the end of the message was read
	open  func() io.Reader // openReader, bound once
}

// timer returns the messageTimer of c, set up for a new message.
func (c *Conn) messageTimer() *messageTimer {
	t := c.timer
	if t == nil {
		t = &messageTimer{c: c}
		t.open = t.openReader
		c.timer = t
	}
	t.r, t.start, t.end = nil, time.Now(), time.Time{}
	return t
}

// openReader is passed to Session.Data instead of messageReader.open.
func (t *messageTimer) openReader() io.Reader {
	t.r = t.c.data.open()
	return t
}

func (t *messageTimer) Read(b []byte) (int, error) {
	n, err := t.r.Read(b)
	if err == io.EOF && t.end.IsZero() { // a reader returns io.EOF itself, unwrapped
		t.end = time.Now()
	}
	return n, err
}

// transfer returns the time from the start until the end of the message was
// read, 0 if it wasn't.
func (t *messageTimer) transfer() time.Duration {
	if t.end.IsZero() {
		return 0
	}
	return t.end.Sub(t.start)
}
