package mailer

import (
	"context"
	"io"
	"slices"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/deltasmtp/server"
	"github.com/uponusolutions/deltasmtp/tester/testserver"
	"github.com/uponusolutions/go-sasl"
)

// connBackend is a testserver.Backend whose sessions record the TLS state and
// authentication of their connection at DATA, and offer AUTH PLAIN for
// user/password.
type connBackend struct {
	*testserver.Backend

	mu       sync.Mutex
	tls      []bool   // TLS state of the connection per received message
	authed   []bool   // whether the connection was authenticated per received message
	identity []string // the authenticated usernames
}

// state returns copies of the recorded TLS states, authentications and identities.
func (b *connBackend) state() (tls, authed []bool, identity []string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.tls), slices.Clone(b.authed), slices.Clone(b.identity)
}

type connSession struct {
	server.Session
	be   *connBackend
	conn *server.Conn
}

func (b *connBackend) NewSession(ctx context.Context, c *server.Conn) (context.Context, server.Session, error) {
	ctx, s, err := b.Backend.NewSession(ctx, c)
	return ctx, &connSession{Session: s, be: b, conn: c}, err
}

func (s *connSession) Data(ctx context.Context, env *server.Envelope, r func() io.Reader) (string, error) {
	_, isTLS := s.conn.TLSConnectionState()
	s.be.mu.Lock()
	s.be.tls = append(s.be.tls, isTLS)
	s.be.authed = append(s.be.authed, s.conn.Authenticated())
	s.be.mu.Unlock()
	return s.Session.Data(ctx, env, r)
}

func (*connSession) AuthMechanisms(context.Context) []string { return []string{sasl.Plain} }

func (s *connSession) Auth(context.Context, string) (sasl.Server, error) {
	return sasl.NewPlainServer(func(_, username, password string) error {
		if username != "user" || password != "password" {
			return deltasmtp.ErrAuthFailed
		}
		s.be.mu.Lock()
		s.be.identity = append(s.be.identity, username)
		s.be.mu.Unlock()
		return nil
	}), nil
}

// startConnServer starts a test server with a connBackend.
func startConnServer(t *testing.T, opts ...server.Option) (string, *connBackend) {
	t.Helper()
	be := &connBackend{Backend: testserver.NewBackend()}
	srv := testserver.Standard(append([]server.Option{serverBase, server.WithBackend(be)}, opts...)...)
	l, err := srv.Listen()
	require.NoError(t, err)
	go func() { _ = srv.Serve(context.Background(), l) }()
	t.Cleanup(func() { _ = srv.Close() })
	return l.Addr().String(), be
}

// SecurityTLS delivers over implicit TLS (RFC 8314) to a server expecting TLS
// from the first byte.
func TestSecurityTLSImplicit(t *testing.T) {
	addr, be := startConnServer(t, server.WithImplicitTLS(true))
	m := New(withTestServer(addr), WithSecurity(SecurityTLS))
	t.Cleanup(func() { _ = m.Terminate() })

	const msg = "Subject: x\r\n\r\nbody\r\n"
	from, rcpts := "alice@internal.com", []string{"bob@x.org"}
	res, err := m.Send(t.Context(), from, rcpts, msg)
	require.NoError(t, err)
	require.Len(t, res.Responses, 1)
	assert.Empty(t, res.Failures)

	mail, ok := be.Load(from, rcpts)
	require.True(t, ok)
	assert.Equal(t, msg, string(mail.Data))
	tls, _, _ := be.state()
	assert.Equal(t, []bool{true}, tls, "the message arrived over TLS")
}

// SecurityTLS doesn't fall back to plain against a server without implicit TLS.
func TestSecurityTLSAgainstPlainServer(t *testing.T) {
	addr, be := startConnServer(t)
	m := New(withTestServer(addr), WithSecurity(SecurityTLS))
	t.Cleanup(func() { _ = m.Terminate() })

	res, err := m.Send(t.Context(), "alice@internal.com", []string{"bob@x.org"}, "Subject: x\r\n\r\nbody\r\n")
	require.Error(t, err)
	require.Len(t, res.Failures, 1)
	assert.Empty(t, res.Responses)
	tls, _, _ := be.state()
	assert.Empty(t, tls, "nothing was delivered")
}

// A mailer with a SASL client authenticates with AUTH PLAIN after STARTTLS (and
// with implicit TLS) and delivers on the authenticated connection.
func TestSASLAuthSuccess(t *testing.T) {
	for name, tc := range map[string]struct {
		security Security
		opts     []server.Option
	}{
		"starttls": {SecurityStartTLS, nil},
		"tls":      {SecurityTLS, []server.Option{server.WithImplicitTLS(true)}},
	} {
		t.Run(name, func(t *testing.T) {
			addr, be := startConnServer(t, append(tc.opts, server.WithEnforceAuthentication(true))...)
			m := New(withTestServer(addr), WithSecurity(tc.security),
				WithSASLClient(sasl.NewPlainClient("", "user", "password")))
			t.Cleanup(func() { _ = m.Terminate() })

			from, rcpts := "alice@internal.com", []string{"bob@x.org"}
			res, err := m.Send(t.Context(), from, rcpts, "Subject: x\r\n\r\nbody\r\n")
			require.NoError(t, err)
			require.Len(t, res.Responses, 1)

			_, ok := be.Load(from, rcpts)
			require.True(t, ok)
			tls, authed, identity := be.state()
			assert.Equal(t, []string{"user"}, identity)
			assert.Equal(t, []bool{true}, authed)
			assert.Equal(t, []bool{true}, tls)
		})
	}
}

// A wrong password fails the send with the 535 rejection as permanent failure
// of every recipient, no transaction is started and the connection is closed.
func TestSASLAuthWrongPassword(t *testing.T) {
	addr, be := startConnServer(t)
	m := New(withTestServer(addr), WithSASLClient(sasl.NewPlainClient("", "user", "wrong")))
	t.Cleanup(func() { _ = m.Terminate() })

	rcpts := []string{"bob@x.org", "carol@x.org"}
	res, err := m.Send(t.Context(), "alice@internal.com", rcpts, "Subject: x\r\n\r\nbody\r\n")
	var status *deltasmtp.StatusError
	require.ErrorAs(t, err, &status)
	assert.Equal(t, 535, status.Code)
	assert.Equal(t, deltasmtp.EnhancedCode{5, 7, 8}, status.EnhancedCode)

	assert.Empty(t, res.Responses)
	require.Len(t, res.Failures, 1)
	assert.Equal(t, rcpts, res.Failures[0].Rcpts)
	assert.ErrorIs(t, res.Failures[0].Error, err)
	assert.True(t, res.Failures[0].Permanent())

	tls, _, identity := be.state()
	assert.Empty(t, identity)
	assert.Empty(t, tls, "nothing was delivered")
	assert.False(t, m.Connected())
}
