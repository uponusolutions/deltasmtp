package server_test

import (
	"context"
	"io"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/deltasmtp/server"
)

type baseOnlySession struct{ server.BaseSession }

func (baseOnlySession) Data(_ context.Context, _ *server.Envelope, r func() io.Reader) (string, error) {
	_, err := io.Copy(io.Discard, r())
	return "", err
}

func (baseOnlySession) Rcpt(context.Context, string, *deltasmtp.RcptOptions) error { return nil }

// A session embedding BaseSession only has to implement Rcpt and Data.
var _ server.Session = baseOnlySession{}

// Rcpt and Data decide what the server accepts, BaseSession alone isn't a Session: a
// session which forgets one doesn't compile.
func TestBaseSessionIsNoSession(t *testing.T) {
	_, ok := any(server.BaseSession{}).(server.Session)
	require.False(t, ok)
	_, ok = any(struct {
		server.BaseSession
		onlyData
	}{}).(server.Session)
	require.False(t, ok, "Rcpt is missing")
}

type onlyData struct{}

func (onlyData) Data(context.Context, *server.Envelope, func() io.Reader) (string, error) {
	return "", nil
}

func TestBaseSessionDefaults(t *testing.T) {
	var s server.BaseSession
	ctx := context.Background()

	got, err := s.Reset(ctx, false)
	require.NoError(t, err)
	require.Equal(t, ctx, got)
	require.NoError(t, s.Mail(ctx, "a@b", nil))
}

// BaseSession implements none of the optional interfaces, so the server
// defaults apply: a session embedding it and implementing only AuthMechanisms
// isn't silently an AuthSession with an Auth rejecting everything.
func TestBaseSessionNoOptionalInterfaces(t *testing.T) {
	var s server.Session = baseOnlySession{}
	_, ok := s.(server.LoggerSession)
	require.False(t, ok)
	_, ok = s.(server.VerifySession)
	require.False(t, ok)
	_, ok = s.(server.AuthSession)
	require.False(t, ok)
	_, ok = s.(server.STARTTLSSession)
	require.False(t, ok)
}

// The example server works with BaseSession: no AUTH is offered and VRFY
// gets the default reply.
func TestBaseSessionServer(t *testing.T) {
	be := server.BackendFunc(func(ctx context.Context, _ *server.Conn) (context.Context, server.Session, error) {
		return ctx, baseOnlySession{}, nil
	})
	_, _, c, scanner, caps := testServerEhlo(t, nil, server.WithBackend(be))
	for capability := range caps {
		require.NotContains(t, capability, "AUTH")
	}
	expect(t, c, scanner, "VRFY <a@example.org>", "252 2.5.0 ")
	expect(t, c, scanner, "MAIL FROM:<a@example.org>", "250 ")
	expect(t, c, scanner, "RCPT TO:<b@example.org>", "250 ")
	expect(t, c, scanner, "DATA", "354 ")
	expect(t, c, scanner, "Hey\r\n.", "250 ")
}
