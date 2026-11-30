package mailer

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/uponusolutions/deltasmtp/tester"
	"github.com/uponusolutions/go-sasl"
)

// fakeStartTLSServer advertises STARTTLS and AUTH and answers STARTTLS with h.
func fakeStartTLSServer(h tester.FakeHandler) *tester.FakeServer {
	return &tester.FakeServer{
		Extensions: []string{"STARTTLS", "AUTH PLAIN"},
		Handlers:   map[string]tester.FakeHandler{"STARTTLS": h},
	}
}

// The default is mandatory STARTTLS, also as the zero value of Security.
func TestSecurity_Default(t *testing.T) {
	require.Equal(t, SecurityStartTLS, DefaultConfig().extra.security)
	var zero Security
	require.Equal(t, SecurityStartTLS, zero)
}

// H1: with mandatory STARTTLS (the default), a rejected STARTTLS must not leave a plaintext
// connection behind that a later Send silently reuses.
func TestSecurity_StartTLSRejectedNoPlaintextReuse(t *testing.T) {
	f := fakeStartTLSServer(func(s *tester.FakeSession, _ string) bool {
		s.Reply("454 TLS not available")
		return true
	})
	c := New(WithServerAddresses(f.Listen(t)))

	for range 2 {
		msg := "Subject: x\r\n\r\nsecret\r\n"
		_, err := c.Send(t.Context(), "from@example.com", []string{"to@example.com"}, msg)
		require.Error(t, err)
		assert.False(t, c.Connected(), "plaintext connection must be closed")
	}
	assert.False(t, f.Received("MAIL"), "envelope was sent in cleartext")
	assert.False(t, f.Received("DATA"), "body was sent in cleartext")
}

// H2: with SecurityPreferStartTLS a failed TLS handshake falls back to
// plain and still authenticates. This is intended and documented; mandatory
// STARTTLS must never send the credentials.
func TestSecurity_BrokenHandshakeAuth(t *testing.T) {
	for security, wantAuth := range map[Security]bool{
		SecurityPreferStartTLS: true,
		SecurityStartTLS:       false,
	} {
		f := fakeStartTLSServer(func(s *tester.FakeSession, _ string) bool {
			s.Reply("220 ready")
			return false // break the handshake
		})
		c := New(
			WithServerAddresses(f.Listen(t)),
			WithSecurity(security),
			WithSASLClient(sasl.NewPlainClient("", "user", "password")),
		)

		_ = c.Connect(t.Context())
		_ = c.Terminate()

		assert.Equal(t, wantAuth, f.Received("AUTH"), "security %d", security)
	}
}

// A server without STARTTLS fails mandatory STARTTLS with ErrNoSTARTTLS, a
// temporary failure: the mail is deferred, not bounced.
func TestSecurity_NoSTARTTLSTemporary(t *testing.T) {
	f := &tester.FakeServer{}
	c := New(WithServerAddresses(f.Listen(t)))

	res, err := c.Send(t.Context(), "from@example.com", []string{"to@example.com"}, "Subject: x\r\n\r\n")
	require.ErrorIs(t, err, ErrNoSTARTTLS)
	require.Len(t, res.Failures, 1)
	assert.True(t, res.Failures[0].Temporary())
	assert.False(t, f.Received("MAIL"))
}

// A Security value that isn't one of the constants doesn't fall back to a plain
// connection: nothing is dialed.
func TestUnknownSecurity(t *testing.T) {
	f := &tester.FakeServer{}
	addr := f.Listen(t)
	m := New(WithServerAddresses(addr), WithSecurity(Security(7)))
	t.Cleanup(func() { _ = m.Terminate() })

	res, err := m.Send(t.Context(), "alice@internal.com", []string{"bob@x.org"}, "Subject: x\r\n\r\nx\r\n")
	require.ErrorIs(t, err, ErrUnknownSecurity)
	require.Len(t, res.Failures, 1)
	require.True(t, res.Failures[0].Permanent())
	require.Empty(t, f.Commands(), "nothing was sent")
}
