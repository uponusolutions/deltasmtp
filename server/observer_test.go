package server_test

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/deltasmtp/server"
)

type observerKey struct{}

// observer records the calls of a server.Observer as strings.
type observer struct {
	mu     sync.Mutex
	events []string
	ended  chan struct{} // closed by ConnEnd
}

func newObserver() *observer {
	return &observer{ended: make(chan struct{})}
}

func (o *observer) add(format string, args ...any) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.events = append(o.events, fmt.Sprintf(format, args...))
}

// wait returns the events once the connection ended.
func (o *observer) wait(t *testing.T) []string {
	t.Helper()
	select {
	case <-o.ended:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "ConnEnd not called")
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.events
}

func (o *observer) ConnStart(ctx context.Context, _ *server.Conn) context.Context {
	o.add("ConnStart")
	return context.WithValue(ctx, observerKey{}, "conn")
}

func (o *observer) ConnEnd(ctx context.Context, _ *server.Conn, err error) {
	o.add("ConnEnd %s %v", ctx.Value(observerKey{}), err)
	close(o.ended) // panics if called twice
}

func (o *observer) MessageStart(ctx context.Context, _ *server.Conn, env *server.Envelope) context.Context {
	o.add("MessageStart %s %d", ctx.Value(observerKey{}), len(env.Rcpts))
	return context.WithValue(ctx, observerKey{}, "message")
}

func (o *observer) ConnRefused(_ context.Context, _ *server.Conn, err error) {
	o.add("ConnRefused %v", err)
}

func (o *observer) MessageEnd(ctx context.Context, _ *server.Conn, size int64, transfer time.Duration, err error) {
	o.add("MessageEnd %s %d %t %v", ctx.Value(observerKey{}), size, transfer > 0, err)
}

// snapshot returns the events so far.
func (o *observer) snapshot() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.events)
}

func (o *observer) Rejected(ctx context.Context, _ *server.Conn, cmd string, reply *deltasmtp.StatusError) {
	o.add("Rejected %s %s %d", ctx.Value(observerKey{}), cmd, reply.Code)
}

// ctxSession records the observer context values passed to the backend.
type ctxSession struct {
	server.BaseSession

	values chan any
}

func (ctxSession) Rcpt(context.Context, string, *deltasmtp.RcptOptions) error { return nil }

func (s ctxSession) Data(ctx context.Context, _ *server.Envelope, r func() io.Reader) (string, error) {
	s.values <- ctx.Value(observerKey{})
	if _, err := io.Copy(io.Discard, r()); err != nil {
		return "", err
	}
	return "", nil
}

func TestObserverContexts(t *testing.T) {
	o := newObserver()
	values := make(chan any, 2)
	be := server.BackendFunc(func(ctx context.Context, _ *server.Conn) (context.Context, server.Session, error) {
		values <- ctx.Value(observerKey{})
		return ctx, ctxSession{values: values}, nil
	})
	_, _, c, scanner := testServerGreeted(t, nil, server.WithBackend(be), server.WithObserver(o))

	expect(t, c, scanner, "HELO localhost", "250 ")
	expect(t, c, scanner, "MAIL FROM:<a@example.com>", "250 ")
	expect(t, c, scanner, "RCPT TO:<b@example.com>", "250 ")
	expect(t, c, scanner, "DATA", "354 ")
	expect(t, c, scanner, "Hello\r\n..dot\r\n.", "250 ")
	expect(t, c, scanner, "QUIT", "221 ")

	assert.Equal(t, "conn", <-values, "NewSession gets the context of ConnStart")
	assert.Equal(t, "message", <-values, "Data gets the context of MessageStart")
	assert.Equal(t, []string{
		"ConnStart",
		"MessageStart conn 1",
		"MessageEnd message 13 true <nil>", // "Hello\r\n.dot\r\n", unstuffed, read to the end
		"ConnEnd conn <nil>",
	}, o.wait(t))
}

func TestObserverBdat(t *testing.T) {
	o := newObserver()
	_, _, c, scanner := testServerAuthenticated(t, nil, server.WithObserver(o))

	expect(t, c, scanner, "MAIL FROM:<a@example.com>", "250 ")
	expect(t, c, scanner, "RCPT TO:<b@example.com>", "250 ")
	expect(t, c, scanner, "RCPT TO:<c@example.com>", "250 ")
	bdat(t, c, scanner, "BDAT 4\r\nabcd", "250 2.0.0 Continue")
	bdat(t, c, scanner, "BDAT 3 LAST\r\nefg", "250 ")

	// RSET instead of the next chunk accepts nothing.
	expect(t, c, scanner, "MAIL FROM:<a@example.com>", "250 ")
	expect(t, c, scanner, "RCPT TO:<b@example.com>", "250 ")
	bdat(t, c, scanner, "BDAT 2\r\nab", "250 2.0.0 Continue")
	expect(t, c, scanner, "RSET", "250 ")
	expect(t, c, scanner, "QUIT", "221 ")

	assert.Equal(t, []string{
		"ConnStart",
		"MessageStart conn 2",
		"MessageEnd message 7 true <nil>",
		"MessageStart conn 1",
		"MessageEnd message 2 false " + deltasmtp.ErrBDATReset.Error(), // the end was never read
		"ConnEnd conn <nil>",
	}, o.wait(t))
}

func TestObserverRejected(t *testing.T) {
	o := newObserver()
	be := &backend{dataErrQueue: []error{errRejected}}
	_, _, c, scanner := testServerAuthenticated(t, be, server.WithObserver(o))

	expect(t, c, scanner, "RCPT TO:<b@example.com>", "503 ")
	expect(t, c, scanner, "MAIL FROM:<a@example.com>", "250 ")
	expect(t, c, scanner, "RCPT TO:<b@example.com>", "250 ")
	expect(t, c, scanner, "DATA", "554 ") // rejected before reading
	expect(t, c, scanner, "QUIT", "221 ")

	assert.Equal(t, []string{
		"ConnStart",
		"Rejected conn RCPT 503",
		"MessageStart conn 1",
		"MessageEnd message 0 false " + errRejected.Error(),
		"Rejected conn DATA 554",
		"ConnEnd conn <nil>",
	}, o.wait(t))
}

// ConnEnd is called once, also if Session.Close panics.
func TestObserverClosePanics(t *testing.T) {
	o := newObserver()
	_, _, c, scanner := testServerGreeted(t, &backend{panicOnClose: true}, server.WithObserver(o))
	expect(t, c, scanner, "QUIT", "221 ")

	events := o.wait(t)
	require.Len(t, events, 3)
	assert.Equal(t, []string{"ConnStart", "Rejected conn  421"}, events[:2]) // the reply to the panic
	assert.Contains(t, events[2], "ConnEnd conn recovered from panic")
}

// A connection over the limit is refused, with the reason.
func TestObserverRefused(t *testing.T) {
	o := newObserver()
	_, _, c, _ := testServerGreeted(t, nil, server.WithObserver(o), server.WithMaxConnections(1))

	c2, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", c.RemoteAddr().String())
	require.NoError(t, err)
	defer func() { _ = c2.Close() }()
	reply, err := io.ReadAll(c2)
	require.NoError(t, err)
	assert.Contains(t, string(reply), "421 ")

	want := []string{"ConnStart", "ConnRefused " + server.ErrConnectionLimit.Error()}
	assert.Eventually(t, func() bool { return slices.Equal(want, o.snapshot()) }, 5*time.Second, time.Millisecond)
}

// The last reply before the server closes the connection after a limit is a
// rejection, the session and message end with ErrLimitExceeded.
func TestObserverLimit(t *testing.T) {
	o := newObserver()
	_, _, c, scanner := testServerAuthenticated(t, nil, server.WithObserver(o), server.WithMaxMessageBytes(4))

	expect(t, c, scanner, "MAIL FROM:<a@example.com>", "250 ")
	expect(t, c, scanner, "RCPT TO:<b@example.com>", "250 ")
	expect(t, c, scanner, "DATA", "354 ")
	expect(t, c, scanner, "too large\r\n.", "552 ")

	events := o.wait(t)
	require.Len(t, events, 5)
	assert.Equal(t, "Rejected conn DATA 552", events[3])
	assert.Contains(t, events[2], "MessageEnd message 4 false ")
	assert.Contains(t, events[4], "ConnEnd conn ")
}

// ErrLimitExceeded is matched by the limits ending a session, ErrPanic by a panic.
func TestObserverErrors(t *testing.T) {
	o := &errObserver{observer: newObserver(), errs: make(chan error, 2)}
	_, _, c, scanner := testServerAuthenticated(t, nil, server.WithObserver(o), server.WithMaxMessageBytes(4))
	expect(t, c, scanner, "MAIL FROM:<a@example.com>", "250 ")
	expect(t, c, scanner, "RCPT TO:<b@example.com>", "250 ")
	expect(t, c, scanner, "DATA", "354 ")
	expect(t, c, scanner, "too large\r\n.", "552 ")
	require.ErrorIs(t, <-o.errs, server.ErrLimitExceeded) // MessageEnd
	require.ErrorIs(t, <-o.errs, server.ErrLimitExceeded) // ConnEnd

	o = &errObserver{observer: newObserver(), errs: make(chan error, 1)}
	_, _, c, scanner = testServerGreeted(t, &backend{panicOnMail: true}, server.WithObserver(o))
	expect(t, c, scanner, "HELO localhost", "250 ")
	expect(t, c, scanner, "MAIL FROM:<a@example.com>", "421 ")
	require.ErrorIs(t, <-o.errs, server.ErrPanic)
	assert.Contains(t, o.snapshot(), "Rejected conn  421")
}

// errObserver passes the errors of MessageEnd and ConnEnd to errs.
type errObserver struct {
	*observer

	errs chan error
}

func (o *errObserver) MessageEnd(_ context.Context, _ *server.Conn, _ int64, _ time.Duration, err error) {
	o.errs <- err
}

func (o *errObserver) ConnEnd(_ context.Context, _ *server.Conn, err error) {
	o.errs <- err
}

var errRejected = deltasmtp.NewStatus(554, deltasmtp.EnhancedCode{5, 7, 1}, "Rejected").Err()

// bdat sends a BDAT command with its chunk, without a CRLF after it.
func bdat(t *testing.T, c net.Conn, scanner *bufio.Scanner, cmd, prefix string) {
	t.Helper()
	_, err := io.WriteString(c, cmd)
	require.NoError(t, err)
	requirePrefix(t, readReply(t, c, scanner), prefix)
}

// panicSession panics in Data after reading the message.
type panicSession struct{ server.BaseSession }

func (panicSession) Rcpt(context.Context, string, *deltasmtp.RcptOptions) error { return nil }

func (panicSession) Data(_ context.Context, _ *server.Envelope, r func() io.Reader) (string, error) {
	_, _ = io.Copy(io.Discard, r())
	panic("backend bug")
}

// A panic of Session.Data ends the message as well, with ErrPanic.
func TestObserverDataPanics(t *testing.T) {
	o := newObserver()
	be := server.BackendFunc(func(ctx context.Context, _ *server.Conn) (context.Context, server.Session, error) {
		return ctx, panicSession{}, nil
	})
	_, _, c, scanner := testServerGreeted(t, nil, server.WithBackend(be), server.WithObserver(o))
	expect(t, c, scanner, "HELO localhost", "250 ")
	expect(t, c, scanner, "MAIL FROM:<a@example.com>", "250 ")
	expect(t, c, scanner, "RCPT TO:<b@example.com>", "250 ")
	expect(t, c, scanner, "DATA", "354 ")
	expect(t, c, scanner, "Hi\r\n.", "421 ")

	assert.Equal(t, []string{
		"ConnStart",
		"MessageStart conn 1",
		"MessageEnd message 4 true " + server.ErrPanic.Error(),
		"Rejected conn  421",
		"ConnEnd conn " + server.ErrPanic.Error(),
	}, o.wait(t))
}

// QUIT instead of the next BDAT chunk ends the message with deltasmtp.ErrBDATQuit.
func TestObserverBdatQuit(t *testing.T) {
	o := newObserver()
	_, _, c, scanner := testServerAuthenticated(t, nil, server.WithObserver(o))
	expect(t, c, scanner, "MAIL FROM:<a@example.com>", "250 ")
	expect(t, c, scanner, "RCPT TO:<b@example.com>", "250 ")
	bdat(t, c, scanner, "BDAT 2\r\nab", "250 2.0.0 Continue")
	expect(t, c, scanner, "QUIT", "221 ")

	assert.Equal(t, []string{
		"ConnStart",
		"MessageStart conn 1",
		"MessageEnd message 2 false " + deltasmtp.ErrBDATQuit.Error(),
		"ConnEnd conn <nil>",
	}, o.wait(t))
}

// A backend refusing the client in NewSession (e.g. 554 for a blocked
// client) is a rejection: its reply replaces the greeting.
func TestObserverNewSessionRejected(t *testing.T) {
	o := newObserver()
	blocked := deltasmtp.NewStatus(554, deltasmtp.EnhancedCode{5, 7, 1}, "Blocked").Err()
	s := server.New(server.WithAddr("127.0.0.1:0"), server.WithObserver(o),
		server.WithBackend(server.BackendFunc(
			func(ctx context.Context, _ *server.Conn) (context.Context, server.Session, error) {
				return ctx, nil, blocked
			})))
	l, err := s.Listen()
	require.NoError(t, err)
	go func() { _ = s.Serve(t.Context(), l) }()
	t.Cleanup(func() { _ = s.Close() })

	c, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", l.Addr().String())
	require.NoError(t, err)
	defer func() { _ = c.Close() }()
	reply, err := io.ReadAll(c)
	require.NoError(t, err)
	assert.Equal(t, "554 5.7.1 Blocked\r\n", string(reply))

	events := o.wait(t)
	require.Len(t, events, 3)
	assert.Equal(t, []string{"ConnStart", "Rejected conn  554"}, events[:2])
	assert.Contains(t, events[2], "ConnEnd conn couldn't create session")
}
