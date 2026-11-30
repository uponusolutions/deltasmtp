package server_test

import (
	"bufio"
	"context"
	"crypto/tls"
	"io"
	"net"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/uponusolutions/deltasmtp/server"
)

func TestServerEnforceSecureConnection(t *testing.T) {
	_, _, c, scanner, caps := testServerEhlo(t, nil, server.WithEnforceSecureConnection(true))
	require.True(t, caps["AUTH PLAIN"], "AUTH PLAIN capability is missing when auth is enabled")

	// STARTTLS is enforced
	expect(t, c, scanner, authPlain, "530 ")
}

func TestServerEnforceSecureConnectionImplicitTls(t *testing.T) {
	be := &backend{clientTls: true}
	_, _, c, scanner, caps := testServerEhlo(t, be,
		server.WithEnforceSecureConnection(true),
		server.WithImplicitTLS(true),
		server.WithTLSConfig(tlsConfig(t)),
	)
	require.True(t, caps["AUTH PLAIN"], "AUTH PLAIN capability is missing when auth is enabled")

	expect(t, c, scanner, authPlain, "235 ")
}

func TestServerEnforceSecureConnectionStartTls(t *testing.T) {
	_, _, c, scanner, caps := testServerEhlo(t, nil,
		server.WithEnforceSecureConnection(true),
		server.WithTLSConfig(tlsConfig(t)),
	)
	require.True(t, caps["AUTH PLAIN"], "AUTH PLAIN capability is missing when auth is enabled")

	// STARTTLS first
	expect(t, c, scanner, authPlain, "530 ")
}

// requireStartTLSAuth upgrades the connection with STARTTLS and authenticates.
func requireStartTLSAuth(t *testing.T, opts ...server.Option) {
	t.Helper()
	cfg := tlsConfig(t)
	_, _, c, _, _ := testServerEhlo(t, nil, append(opts, server.WithTLSConfig(cfg))...)

	// Read the reply unbuffered, the TLS handshake follows directly.
	_, _ = io.WriteString(c, "STARTTLS\r\n")
	buf := make([]byte, 30)
	_, _ = c.Read(buf)
	require.Equal(t, "220 2.0.0 Ready to start TLS\r\n", string(buf))

	c = tls.Client(c, &tls.Config{InsecureSkipVerify: true, Certificates: cfg.Certificates})
	scanner := bufio.NewScanner(c)

	ehlo(t, c, scanner)
	expect(t, c, scanner, authPlain, "235 ")
}

func TestServerEnforceSecureConnectionStartTlsStarttls(t *testing.T) {
	requireStartTLSAuth(t, server.WithEnforceSecureConnection(true))
}

func TestServerNoEnforceSecureConnectionStartTlsStarttls(t *testing.T) {
	requireStartTLSAuth(t, server.WithEnforceAuthentication(true), server.WithEnforceSecureConnection(false))
}

// RFC 3207 section 4.2: the server discards the EHLO knowledge and the
// authentication after STARTTLS.
func TestServerStartTlsDiscardsSettings(t *testing.T) {
	_, _, c, scanner, _ := testServerEhlo(t, nil, server.WithTLSConfig(tlsConfig(t)))

	require.Equal(t, "235 2.0.0 Authentication succeeded", send(t, c, scanner, authPlain))
	require.Equal(t, "220 2.0.0 Ready to start TLS", send(t, c, scanner, "STARTTLS"))

	c = tls.Client(c, &tls.Config{InsecureSkipVerify: true})
	scanner = bufio.NewScanner(c)

	// The auth mechanisms from the EHLO before STARTTLS are discarded.
	expect(t, c, scanner, "HELO localhost", "250 ")
	require.Equal(t, "502 5.7.0 Authentication not supported", send(t, c, scanner, authPlain))

	// The authentication is revoked, the client has to authenticate again.
	ehlo(t, c, scanner)
	require.Equal(t, "235 2.0.0 Authentication succeeded", send(t, c, scanner, authPlain))
}

// requireClosedWithin checks that the server closes c within d.
func requireClosedWithin(t *testing.T, c net.Conn, d time.Duration) {
	t.Helper()
	start := time.Now()
	_ = c.SetReadDeadline(start.Add(5 * time.Second))
	_, err := io.Copy(io.Discard, c)
	require.NoError(t, err) // EOF, not the read deadline
	require.Less(t, time.Since(start), d)
}

// A client that never starts the implicit TLS handshake is disconnected after the
// TLS handshake timeout, not the command timeout.
func TestServerTLSHandshakeTimeoutImplicitTLS(t *testing.T) {
	_, _, c, _ := testServer(t, nil,
		server.WithImplicitTLS(true),
		server.WithTLSConfig(tlsConfig(t)),
		server.WithTLSHandshakeTimeout(100*time.Millisecond))

	requireClosedWithin(t, c, 2*time.Second)
}

// A client that never completes the STARTTLS handshake is disconnected after the
// TLS handshake timeout, not the command timeout.
func TestServerTLSHandshakeTimeoutStartTLS(t *testing.T) {
	_, _, c, scanner, _ := testServerEhlo(t, nil,
		server.WithTLSConfig(tlsConfig(t)),
		server.WithTLSHandshakeTimeout(100*time.Millisecond))

	expect(t, c, scanner, "STARTTLS", "220 ")
	requireClosedWithin(t, c, 2*time.Second)
}

// The STARTTLS reply is sent even if the client pipelined a command after it,
// the plain text command is discarded.
func TestServerStartTLSPipelined(t *testing.T) {
	cfg := tlsConfig(t)
	_, _, c, _, _ := testServerEhlo(t, nil, server.WithTLSConfig(cfg))
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))

	_, _ = io.WriteString(c, "STARTTLS\r\nRSET\r\n")
	buf := make([]byte, 30)
	_, err := io.ReadFull(c, buf)
	require.NoError(t, err)
	require.Equal(t, "220 2.0.0 Ready to start TLS\r\n", string(buf))
}

// With implicit TLS the handshake is done before NewSession, the backend sees
// the TLS state (e.g. to check a client certificate).
func TestServerImplicitTLSHandshakeBeforeNewSession(t *testing.T) {
	be := &backend{clientTls: true}
	handshakeComplete := make(chan bool, 1)
	newSession := server.BackendFunc(func(ctx context.Context, c *server.Conn) (context.Context, server.Session, error) {
		state, _ := c.TLSConnectionState()
		handshakeComplete <- state.HandshakeComplete
		return be.NewSession(ctx, c)
	})
	_, _, _, scanner := testServer(t, be,
		server.WithImplicitTLS(true),
		server.WithTLSConfig(tlsConfig(t)),
		server.WithBackend(newSession))

	require.True(t, scanner.Scan())
	requirePrefix(t, scanner.Text(), "220 ")
	require.True(t, <-handshakeComplete)
}

// Close right after STARTTLS closes the TLS connection, the connection swap
// and Close don't race (run with -race).
func TestServerCloseAfterStartTLS(t *testing.T) {
	for range 20 {
		_, s, c, scanner, _ := testServerEhlo(t, nil, server.WithTLSConfig(tlsConfig(t)))
		expect(t, c, scanner, "STARTTLS", "220 ")

		tc := tls.Client(c, &tls.Config{InsecureSkipVerify: true})
		require.NoError(t, tc.Handshake())
		require.NoError(t, s.Close())

		_ = tc.SetDeadline(time.Now().Add(5 * time.Second))
		_, err := io.Copy(io.Discard, tc)
		require.NotErrorIs(t, err, os.ErrDeadlineExceeded, "connection must be closed")
	}
}

// The greeting after an implicit TLS handshake is written under the command
// timeout, not the remaining handshake deadline: a slow NewSession (e.g. DNS
// lookups) doesn't lose it.
func TestServerImplicitTLSSlowNewSessionGreets(t *testing.T) {
	be := &backend{clientTls: true}
	slow := server.BackendFunc(func(ctx context.Context, c *server.Conn) (context.Context, server.Session, error) {
		time.Sleep(300 * time.Millisecond)
		return be.NewSession(ctx, c)
	})
	_, _, _, scanner := testServer(t, be,
		server.WithImplicitTLS(true),
		server.WithTLSConfig(tlsConfig(t)),
		server.WithTLSHandshakeTimeout(200*time.Millisecond),
		server.WithBackend(slow))

	require.True(t, scanner.Scan(), "no greeting")
	requirePrefix(t, scanner.Text(), "220 ")
}

// STARTTLS isn't accepted during a transaction, its envelope was negotiated
// in plain text. After RSET it is.
func TestServerStartTLSDuringTransaction(t *testing.T) {
	_, _, c, scanner, _ := testServerEhlo(t, nil, server.WithTLSConfig(tlsConfig(t)))

	expect(t, c, scanner, "MAIL FROM:<root@nsa.gov>", "250 ")
	expect(t, c, scanner, "STARTTLS", "503 5.5.1 ")
	expect(t, c, scanner, "RSET", "250 ")
	require.Equal(t, "220 2.0.0 Ready to start TLS", send(t, c, scanner, "STARTTLS"))
}
