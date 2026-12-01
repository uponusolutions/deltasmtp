package server_test

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/uponusolutions/deltasmtp"

	"github.com/uponusolutions/deltasmtp/server"
)

// resetSession returns the given context and error from Reset and records the contexts
// passed to Mail and Close.
type resetSession struct {
	server.BaseSession
	resetCtx context.Context
	resetErr error
	mailCtx  chan context.Context
	closeCtx chan context.Context
}

func (s *resetSession) Reset(context.Context, bool) (context.Context, error) {
	return s.resetCtx, s.resetErr
}

func (s *resetSession) Mail(ctx context.Context, _ string, _ *deltasmtp.MailOptions) error {
	s.mailCtx <- ctx
	return nil
}

func (*resetSession) Rcpt(context.Context, string, *deltasmtp.RcptOptions) error { return nil }

func (s *resetSession) Close(ctx context.Context, _ error) { s.closeCtx <- ctx }

func (*resetSession) Data(_ context.Context, _ *server.Envelope, r func() io.Reader) (string, error) {
	_, err := io.Copy(io.Discard, r())
	return "", err
}

func resetBackend(s *resetSession) server.Option {
	return server.WithBackend(server.BackendFunc(
		func(ctx context.Context, _ *server.Conn) (context.Context, server.Session, error) {
			return ctx, s, nil
		}))
}

// A nil context returned by Reset must not replace the context of the session.
func TestResetNilContextKeepsContext(t *testing.T) {
	s := &resetSession{mailCtx: make(chan context.Context, 2), closeCtx: make(chan context.Context, 1)}
	_, _, c, scanner, _ := testServerEhlo(t, nil, resetBackend(s))

	expect(t, c, scanner, "RSET", "250")
	expect(t, c, scanner, "MAIL FROM:<a@example.org>", "250")
	require.NotNil(t, <-s.mailCtx)

	_ = c.Close()
	require.NotNil(t, <-s.closeCtx)
}

// A failing Reset usually returns a nil context, Close and the logging must still get one.
func TestResetErrorKeepsContext(t *testing.T) {
	s := &resetSession{
		resetErr: errors.New("reset failed"),
		mailCtx:  make(chan context.Context, 1),
		closeCtx: make(chan context.Context, 1),
	}
	_, _, c, scanner, _ := testServerEhlo(t, nil, resetBackend(s))

	_, _ = io.WriteString(c, "RSET\r\n")
	_ = scanner.Scan()
	require.NotNil(t, <-s.closeCtx)
}

// A rejection from Reset is sent as reply and the session goes on, still with
// its context.
func TestResetRejectionKeepsContext(t *testing.T) {
	s := &resetSession{
		resetErr: deltasmtp.NewStatus(451, deltasmtp.EnhancedCode{4, 3, 0}, "try again").Err(),
		mailCtx:  make(chan context.Context, 1),
		closeCtx: make(chan context.Context, 1),
	}
	_, _, c, scanner, _ := testServerEhlo(t, nil, resetBackend(s))

	expect(t, c, scanner, "RSET", "451 4.3.0 try again")
	expect(t, c, scanner, "MAIL FROM:<a@example.org>", "250")
	require.NotNil(t, <-s.mailCtx)
}

// helloSession rejects Reset with resetErr and records what the connection
// knows about the client at MAIL.
type helloSession struct {
	server.BaseSession
	conn     *server.Conn
	resetErr error
	hostname string
	esmtp    bool
}

func (s *helloSession) Reset(ctx context.Context, _ bool) (context.Context, error) {
	return ctx, s.resetErr
}

func (s *helloSession) Mail(context.Context, string, *deltasmtp.MailOptions) error {
	s.hostname, s.esmtp = s.conn.Hostname(), s.conn.ESMTP()
	return nil
}

func (*helloSession) Rcpt(context.Context, string, *deltasmtp.RcptOptions) error { return nil }

func (*helloSession) Data(context.Context, *server.Envelope, func() io.Reader) (string, error) {
	return "", nil
}

// A greeting rejected by Reset doesn't change what the client negotiated
// before: the session goes on with the earlier EHLO.
func TestGreetResetRejectionKeepsClient(t *testing.T) {
	s := &helloSession{}
	_, _, c, scanner, _ := testServerEhlo(t, nil, server.WithBackend(server.BackendFunc(
		func(ctx context.Context, conn *server.Conn) (context.Context, server.Session, error) {
			s.conn = conn
			return ctx, s, nil
		})))

	s.resetErr = deltasmtp.NewStatus(451, deltasmtp.EnhancedCode{4, 3, 0}, "try again").Err()
	expect(t, c, scanner, "HELO other.example", "451 4.3.0 try again")
	s.resetErr = nil
	expect(t, c, scanner, "MAIL FROM:<a@example.org>", "250")
	require.True(t, s.esmtp, "still the EHLO")
	require.Equal(t, "localhost", s.hostname)
}
