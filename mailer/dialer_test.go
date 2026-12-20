package mailer

import (
	"context"
	"net"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/uponusolutions/deltasmtp/client"
	"github.com/uponusolutions/deltasmtp/tester"
)

// A dialer of client.WithDialer opens every connection of the mailer, also the
// one SecurityPreferStartTLS falls back to after a failed STARTTLS. It gets the
// configured server address, whatever it connects to.
func TestWithDialer(t *testing.T) {
	for name, tc := range map[string]struct {
		server    *tester.FakeServer
		wantDials int32
	}{
		// ErrNoSTARTTLS: the connection goes on without TLS, no redial.
		"no STARTTLS": {server: &tester.FakeServer{}, wantDials: 1},
		// The handshake fails, the connection is closed: plain on a new one.
		"STARTTLS fails": {server: fakeStartTLSServer(func(s *tester.FakeSession, _ string) bool {
			s.Reply("220 ready")
			return false // break the handshake
		}), wantDials: 2},
	} {
		t.Run(name, func(t *testing.T) {
			addr := tc.server.Listen(t)
			var dials atomic.Int32
			var d net.Dialer
			dialer := func(ctx context.Context, network, address string) (net.Conn, error) {
				dials.Add(1)
				assert.Equal(t, "tcp", network)
				assert.Equal(t, "mx.example.org:25", address)
				return d.DialContext(ctx, network, addr) // e.g. through a proxy
			}
			m := New(
				WithServerAddresses("mx.example.org:25"),
				WithSecurity(SecurityPreferStartTLS),
				WithBasic(client.WithDialer(dialer)),
			)
			t.Cleanup(func() { _ = m.Terminate() })

			res, err := m.Send(t.Context(), "from@example.com", []string{"to@example.com"}, "Subject: x\r\n\r\nx\r\n")
			require.NoError(t, err)
			require.NoError(t, res.Err())
			require.Equal(t, tc.wantDials, dials.Load())
			require.Equal(t, "mx.example.org:25", m.ServerAddress())
		})
	}
}
