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

func (s *resetSession) Close(ctx context.Context, _ error) { s.closeCtx <- ctx }

func (*resetSession) Data(_ context.Context, r func() io.Reader) (string, error) {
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
	_, srv, c, scanner, _ := testServerEhlo(t, nil, resetBackend(s))
	defer func() { _ = srv.Close() }()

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
	_, srv, c, scanner, _ := testServerEhlo(t, nil, resetBackend(s))
	defer func() { _ = srv.Close() }()

	_, _ = io.WriteString(c, "RSET\r\n")
	_ = scanner.Scan()
	require.NotNil(t, <-s.closeCtx)
}
