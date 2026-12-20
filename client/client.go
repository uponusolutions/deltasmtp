// Package client implements the client of the Simple Mail Transfer Protocol as defined in RFC 5321.
// It provides basic functionality you need to use deltasmtp.
//
// It also implements the following extensions:
//
//   - 8BITMIME (RFC 1652)
//   - SIZE (RFC 1870)
//   - ENHANCEDSTATUSCODES (RFC 2034)
//   - DELIVERBY (RFC 2852)
//   - PIPELINING (RFC 2920)
//   - CHUNKING (RFC 3030)
//   - STARTTLS (RFC 3207)
//   - DSN (RFC 3461, RFC 6533)
//   - AUTH (RFC 4954)
//   - SMTPUTF8 (RFC 6531)
//   - MT-PRIORITY (RFC 6710)
//   - RRVS (RFC 7293)
//   - REQUIRETLS (RFC 8689)
//   - LIMITS (RFC 9422)
//   - XOORG (Exchange Online)
//
// Additional extensions may be handled by other packages.
package client

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/deltasmtp/internal/deadline"
	"github.com/uponusolutions/deltasmtp/internal/idn"
	"github.com/uponusolutions/deltasmtp/internal/smtpreader"
	"github.com/uponusolutions/deltasmtp/internal/smtpwriter"
)

// Client is an SMTP client for a single connection at a time. It is not safe
// for concurrent use.
type Client struct {
	cfg Config

	session  session
	deadline deadline.Renewer // command deadline of session.conn
	receiver *smtpreader.Receiver
	sender   *bufio.Writer

	cmdBuf bytes.Buffer // see cmdBuffer

	// The writers of the message content, reused for every message. The
	// ContentCloser of a message is done with its writer once it is closed.
	dotWriter          smtpwriter.Dot
	bdatWriter         smtpwriter.Bdat
	bdatBufferedWriter smtpwriter.BdatBuffered
	bdatReply          func() error // see bdatReplyFunc
	// content is the ContentCloser of the current message, nil without one. Only
	// it may use the writers, see ContentCloser.connected.
	content *ContentCloser
}

// New returns a new smtp client.
func New(opts ...Option) *Client {
	cfg := DefaultConfig()

	for _, o := range opts {
		o(&cfg)
	}

	return NewFromConfig(cfg)
}

// NewFromConfig returns a new smtp client from existing config.
func NewFromConfig(cfg Config) *Client {
	return &Client{
		cfg: cfg,
	}
}

// Dial connects the client to an SMTP server at addr. The addr must
// include a port, as in "mail.example.com:smtp".
// An existing connection is closed first.
// If an error occurs, the connection is closed. ctx covers the connection
// setup up to the EHLO reply, its error is returned if it ends before.
func (c *Client) Dial(ctx context.Context, addr string) error {
	return c.dial(ctx, addr, false, nil)
}

// DialTLS connects the client to an SMTP server at addr via TLS.
// The addr must include a port, as in "mail.example.com:smtps".
//
// A nil config is equivalent to a zero tls.Config.
// An existing connection is closed first.
// If an error occurs, the connection is closed. ctx covers the connection
// setup up to the EHLO reply, its error is returned if it ends before.
func (c *Client) DialTLS(ctx context.Context, config *tls.Config, addr string) error {
	return c.dial(ctx, addr, true, config)
}

func (c *Client) dial(ctx context.Context, addr string, implicitTLS bool, config *tls.Config) error {
	if c.cfg.observer == nil {
		return c.connect(ctx, addr, implicitTLS, config)
	}
	o := *c.cfg.observer
	ctx = o.DialStart(ctx, addr, implicitTLS)
	err := c.connect(ctx, addr, implicitTLS, config)
	if err == nil {
		c.session.connected = max(sinceStart(), 1) // 0 is unobserved
	}
	o.DialEnd(ctx, c, err)
	return err
}

// start is the reference of sinceStart.
var start = time.Now()

// sinceStart returns the time since start, from the monotonic clock: 8 bytes
// instead of the 24 of a time.Time.
func sinceStart() time.Duration {
	return time.Since(start)
}

// connect is dial without the observer.
func (c *Client) connect(ctx context.Context, addr string, implicitTLS bool, config *tls.Config) error {
	_ = c.Close()
	c.session = session{}

	// An internationalized host is dialed (and verified with TLS) as A-labels,
	// e.g. "mail.bücher.de" as "mail.xn--bcher-kva.de".
	addr, err := idn.HostPort(addr)
	if err != nil {
		return err
	}
	conn, err := c.openConn(ctx, addr)
	if err != nil {
		return err
	}
	c.session.address = addr

	if implicitTLS {
		host, _, _ := net.SplitHostPort(addr)
		if conn, err = c.handshake(ctx, conn, config, host); err != nil {
			return err
		}
	}

	// The greeting and EHLO aren't bound to ctx, a server that never greets
	// would block until the command timeout.
	stop := closeOnDone(ctx, conn)
	err = c.initConn(conn, true)
	if !stop() {
		_ = c.Close()
		err = cmp.Or(err, ctx.Err())
	}
	if ctxErr := ctx.Err(); ctxErr != nil && err != nil && !errors.Is(err, ctxErr) {
		err = fmt.Errorf("%w: %w", ctxErr, err)
	}
	return err
}

// openConn opens a connection to addr with the dialer of WithDialer, otherwise
// with a net.Dialer. A dialer gets the dial timeout through ctx, it may not know
// net.Dialer.Timeout. The context only covers opening the connection, cancelling
// it afterwards doesn't affect the connection.
func (c *Client) openConn(ctx context.Context, addr string) (net.Conn, error) {
	if c.cfg.dialer == nil {
		// A negative Timeout would be a deadline in the past, zero or negative disables it.
		dialer := &net.Dialer{Timeout: max(c.cfg.dialTimeout, 0)}
		return dialer.DialContext(ctx, "tcp", addr)
	}
	if c.cfg.dialTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.cfg.dialTimeout)
		defer cancel()
	}
	return c.cfg.dialer(ctx, "tcp", addr)
}

// handshake starts TLS on conn within the TLS handshake timeout, conn is closed on
// error. A nil config is equivalent to a zero tls.Config, serverName is used if the
// config has none.
func (c *Client) handshake(ctx context.Context, conn net.Conn, config *tls.Config, serverName string) (net.Conn, error) {
	if config == nil {
		config = &tls.Config{}
	}
	if config.ServerName == "" && serverName != "" {
		// Certificates name an internationalized host with A-labels.
		serverName, err := idn.ToASCII(serverName)
		if err != nil {
			_ = conn.Close()
			return nil, err
		}
		// Make a copy to avoid polluting argument
		config = config.Clone()
		config.ServerName = serverName
	}

	tlsConn := tls.Client(conn, config)
	deadline.Set(tlsConn, c.cfg.tlsHandshakeTimeout)
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return tlsConn, nil
}

// initConn sets the underlying network connection for the client,
// expect greeting from the server if enabled and
// calls hello to finish basic setup
func (c *Client) initConn(conn net.Conn, expectGreet bool) error {
	c.setConn(conn)

	if expectGreet {
		if err := c.greet(); err != nil {
			return err
		}
	}

	return c.Hello()
}

// setConn sets the underlying network connection.
func (c *Client) setConn(conn net.Conn) {
	c.session.conn = conn
	c.deadline.Reset()

	if c.receiver != nil {
		c.receiver.Reset(conn)
	} else {
		c.receiver = smtpreader.NewReceiver(conn, c.cfg.readerSize, c.cfg.maxLineLength, c.cfg.maxResponseLines)
	}

	if c.sender != nil {
		c.sender.Reset(conn)
	} else {
		c.sender = bufio.NewWriterSize(conn, c.cfg.writerSize) // a size of 0 or less uses 4 KiB
	}
}

// Close closes the connection.
func (c *Client) Close() (err error) {
	if c.session.conn == nil {
		return nil
	}
	c.receiver.Reset(nil)
	c.sender.Reset(nil)
	c.content = nil
	err = c.session.conn.Close()
	c.session.conn = nil
	if connected := c.session.connected; connected != 0 {
		c.session.connected = 0
		(*c.cfg.observer).Closed(c, sinceStart()-connected)
	}
	return err
}

// flush sends the buffered commands. On an error the connection is closed: the
// commands may be partly sent, the client would wait for replies that never
// come or read them out of sync (bufio.Writer keeps returning the error anyway).
func (c *Client) flush() error {
	if err := c.sender.Flush(); err != nil {
		_ = c.Close()
		return err
	}
	return nil
}

// receiveResponse reads a reply.
//
// Any error other than a *deltasmtp.StatusError reply (e.g. a malformed or too long reply,
// a timeout) may leave the rest of the reply unread. The next command would read
// it as its own reply, so the connection is closed. So it is after a 421 reply, the
// server closes the connection (RFC 5321 section 3.8).
func (c *Client) receiveResponse() (*deltasmtp.Status, error) {
	status, err := c.receiver.ReadResponse()
	if err != nil || status.Code == 421 {
		_ = c.Close()
	}
	return status, err
}

// receiveResponseValid reads a reply and returns it as error if the code isn't expected.
// The connection is closed like in receiveResponse.
func (c *Client) receiveResponseValid(expectCode int) error {
	if !smtpreader.IsCodeUnexpected(421, expectCode) { // the fast path wouldn't tell a 421
		status, err := c.receiveResponse()
		if err == nil && smtpreader.IsCodeUnexpected(status.Code, expectCode) {
			return status.Err()
		}
		return err
	}
	err := c.receiver.ReadResponseValid(expectCode)
	// 0: not a reply, the rest of it may be unread; 421: the server closes the connection
	if code := deltasmtp.StatusCode(err); err != nil && (code == 0 || code == 421) {
		_ = c.Close()
	}
	return err
}

// greet reads the greeting of the server, the connection is closed on an error.
func (c *Client) greet() error {
	// Initial greeting timeout. RFC 5321 recommends 5 minutes.
	c.deadline.Set(c.session.conn, c.cfg.commandTimeout)

	status, err := c.receiveResponse()
	if err != nil {
		return err
	}

	if status.Code != 220 {
		_ = c.Close()
		return status.Err()
	}

	// The first word is the server's name, "" for a greeting with only the code.
	c.session.name, _, _ = strings.Cut(status.Lines[0], " ")
	return nil
}

// Hello sends EHLO, or HELO if the server doesn't support EHLO, and learns the
// extensions of the server. Dial and StartTLS call it, calling it again resets
// the session state on the server. It returns ErrPipeliningNoPendingRequired
// while pipelined replies are pending, the connection is closed on any other error.
func (c *Client) Hello() error {
	// The pending replies would be read as the reply to EHLO.
	if c.pendingReplies() {
		return ErrPipeliningNoPendingRequired
	}

	// EHLO and HELO need a domain (RFC 5321 section 4.1.1.1), a line has no CR or LF.
	if c.cfg.localName == "" || strings.ContainsAny(c.cfg.localName, "\n\r") {
		_ = c.Close()
		return errors.New("smtp: the local name must not be empty or contain CR or LF")
	}
	// The server may not support SMTPUTF8, an internationalized name is sent as
	// A-labels. An ASCII name is used as it is, without allocating.
	name, err := idn.ToASCII(c.cfg.localName)
	if err != nil {
		_ = c.Close()
		// A configuration error like an empty name, not a refusal: a permanent
		// error would bounce every mail.
		return fmt.Errorf("smtp: local name: %w", err)
	}

	err = c.ehlo(name)

	if code := deltasmtp.StatusCode(err); code == 500 || code == 502 {
		// The server doesn't support EHLO, fallback to HELO
		err = c.helo(name)
	}

	if err != nil {
		_ = c.Close()
	}

	return err
}

func (c *Client) setExt(ext map[string]string) {
	c.session.ext = ext
	c.session.pipelining.concluded = false
	c.session.pipelining.pending = 0
	c.session.pipelining.smtputf8 = false // EHLO ends a transaction
}

// cmd sends a command and returns its reply, an error if the code isn't
// expectCode (see smtpreader.IsCodeUnexpected, 0 accepts every code). It doesn't
// pipeline, the command is sent and its reply read at once.
func (c *Client) cmd(expectCode int, message string) (*deltasmtp.Status, error) {
	if c.session.conn == nil {
		return nil, ErrNotConnected
	}

	c.deadline.Set(c.session.conn, c.cfg.commandTimeout)

	_, _ = c.sender.WriteString(message) // a write error is returned by Flush
	_, _ = c.sender.WriteString("\r\n")
	if err := c.flush(); err != nil {
		return nil, err
	}

	status, err := c.receiveResponse()
	if err != nil {
		return nil, err
	}

	if smtpreader.IsCodeUnexpected(status.Code, expectCode) {
		return nil, status.Err()
	}

	return status, nil
}

// helo sends the HELO greeting to the server. It should be used only when the
// server does not support ehlo.
func (c *Client) helo(name string) error {
	c.setExt(nil)
	return c.cmdValid(pipeliningTypeForbidden, 250, "HELO "+name)
}

// ehlo sends the EHLO (extended hello) greeting to the server. It
// should be the preferred greeting for servers that support it.
func (c *Client) ehlo(name string) error {
	status, err := c.cmd(250, "EHLO "+name)
	if err != nil {
		return err
	}
	// The first line is the greeting, every other one an extension.
	ext := make(map[string]string, max(len(status.Lines)-1, 0))
	for i, line := range status.Lines {
		if i > 0 {
			key, value, _ := strings.Cut(line, " ")
			// EHLO keywords are case-insensitive (RFC 5321 section 4.1.1.1).
			ext[strings.ToUpper(key)] = value
		}
	}
	c.setExt(ext)
	return nil
}

// StartTLS sends the STARTTLS command and encrypts all further communication.
// Only servers that advertise the STARTTLS extension support this function.
//
// A nil config is equivalent to a zero tls.Config. If neither config nor serverName
// has a server name, the host of the dialed address is verified.
//
// If the server rejects the command it returns the error and the connection is not
// closed, except for 421 (the server closes it). If the server accepts the command
// but the tls handshake fails, the connection is closed.
func (c *Client) StartTLS(config *tls.Config, serverName string) error {
	if c.pendingReplies() {
		return ErrPipeliningNoPendingRequired
	}

	if err := c.cmdValid(pipeliningTypeForbidden, 220, "STARTTLS"); err != nil {
		return err
	}

	if serverName == "" {
		serverName, _, _ = net.SplitHostPort(c.session.address)
	}
	conn, err := c.handshake(context.Background(), c.session.conn, config, serverName)
	if err != nil {
		_ = c.Close()
		return err
	}

	return c.initConn(conn, false)
}

// CloseOnDone closes the connection once ctx is done, until stop is called, so a
// cancelled context interrupts a blocking command: it fails and the client is
// disconnected. Only the connection is closed, it is safe while c is used.
// If stop returns false, the connection was closed by ctx: call Close to
// disconnect the client.
func (c *Client) CloseOnDone(ctx context.Context) (stop func() bool) {
	return closeOnDone(ctx, c.session.conn)
}

// closeOnDone closes conn once ctx is done, until stop is called.
func closeOnDone(ctx context.Context, conn net.Conn) (stop func() bool) {
	if conn == nil || ctx.Done() == nil { // e.g. context.Background, no allocation
		return func() bool { return true }
	}
	return context.AfterFunc(ctx, func() { _ = conn.Close() })
}
