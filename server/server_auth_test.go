package server_test

import (
	"bytes"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/deltasmtp/server"
)

func TestServerAuthTwice(t *testing.T) {
	_, _, c, scanner, caps := testServerEhlo(t, nil)
	require.True(t, caps["AUTH PLAIN"], "AUTH PLAIN capability is missing when auth is enabled")

	expect(t, c, scanner, "AUTH PLAIN AHVzZXJuYW1lAHBhc3N3b3Jk", "235 ")
	expect(t, c, scanner, "AUTH PLAIN AHVzZXJuYW1lAHBhc3N3b3Jk", "503 5.5.1 Already authenticated")
	expect(t, c, scanner, "AUTH PLAIN AHVzZXJuYW1lAHBhc3N3b3Jk", "503 5.5.1 Already authenticated")
}

func TestServerAuthForbiddenInsideMailTransaction(t *testing.T) {
	_, _, c, scanner, caps := testServerEhlo(t, nil)
	require.True(t, caps["AUTH PLAIN"], "AUTH PLAIN capability is missing when auth is enabled")

	expect(t, c, scanner, "MAIL FROM:<alice@wonderland.book>", "250 ")
	expect(t, c, scanner, "AUTH PLAIN AHVzZXJuYW1lAHBhc3N3b3Jk", "503 5.5.1 ")
}

// AUTH is an ESMTP extension: after HELO the client is told to send EHLO instead
// of getting "unrecognized authentication type" for every mechanism.
func TestServerAuthEnforcedAfterHELO(t *testing.T) {
	_, _, c, scanner := testServerGreeted(t, nil, server.WithEnforceAuthentication(true))

	expect(t, c, scanner, "HELO localhost", "250 ")
	expect(t, c, scanner, "AUTH PLAIN AHVzZXJuYW1lAHBhc3N3b3Jk", "503 5.5.1 Send EHLO first")
	expect(t, c, scanner, "MAIL FROM:<alice@wonderland.book>", "530 ")

	ehlo(t, c, scanner)
	expect(t, c, scanner, "AUTH PLAIN AHVzZXJuYW1lAHBhc3N3b3Jk", "235 ")
	expect(t, c, scanner, "MAIL FROM:<alice@wonderland.book>", "250 ")
}

func TestServerAuthEnforced(t *testing.T) {
	_, _, c, scanner, caps := testServerEhlo(t, nil, server.WithEnforceAuthentication(true))
	require.True(t, caps["AUTH PLAIN"], "AUTH PLAIN capability is missing when auth is enabled")

	expect(t, c, scanner, "MAIL FROM:<alice@wonderland.book>", "530 ")
	expect(t, c, scanner, "AUTH PLAIN AHVzZXJuYW1lAHBhc3N3b3Jk", "235 ")
	expect(t, c, scanner, "MAIL FROM:<alice@wonderland.book>", "250 ")
	expect(t, c, scanner, "RSET", "250 ")
	expect(t, c, scanner, "MAIL FROM:<alice@wonderland.book>", "250 ")
	expect(t, c, scanner, "EHLO Test", "250-")
	readCaps(t, c, scanner) // ignore capabilities, already checked

	// https://datatracker.ietf.org/doc/html/rfc5321#section-4.1.1.5
	// EHLO should behave like RSET and does not reset AUTH in any way.
	expect(t, c, scanner, "MAIL FROM:<alice@wonderland.book>", "250 ")
}

func TestServerAuthMultipleFailedAuth(t *testing.T) {
	_, _, c, scanner, caps := testServerEhlo(t, nil, server.WithEnforceAuthentication(true))
	require.True(t, caps["AUTH PLAIN"], "AUTH PLAIN capability is missing when auth is enabled")

	expect(t, c, scanner, "MAIL FROM:<alice@wonderland.book>", "530 ")
	expect(t, c, scanner, "AUTH PLAIN invalid", "501 5.5.2 Invalid base64 data")
	expect(t, c, scanner, "AUTH PLAIN invalid", "501 5.5.2 Invalid base64 data")
}

func TestServerCancelSASL(t *testing.T) {
	_, _, c, scanner, caps := testServerEhlo(t, nil)
	require.True(t, caps["AUTH PLAIN"], "AUTH PLAIN capability is missing when auth is enabled")

	require.Equal(t, "334 ", send(t, c, scanner, "AUTH PLAIN"))
	expect(t, c, scanner, "*", "501 ")
}

func TestServer_authDisabled(t *testing.T) {
	bei := new(backend)
	bei.authDisabled = true

	_, _, c, scanner, caps := testServerEhlo(t, bei)

	require.False(t, caps["AUTH PLAIN"], "AUTH PLAIN capability is present when auth is disabled")
	require.Equal(t, "502 5.7.0 Authentication not supported", send(t, c, scanner, "AUTH PLAIN"))
}

func TestServer_authWrongMechanism(t *testing.T) {
	bei := new(backend)

	_, _, c, scanner, caps := testServerEhlo(t, bei)

	require.True(t, caps["AUTH PLAIN"], "AUTH PLAIN capability isn't present when auth is enabled")
	require.Equal(t, "504 5.5.4 Unrecognized authentication type", send(t, c, scanner, "AUTH HI"))
}

func TestServer_anonymousUserError(t *testing.T) {
	be, _, c, scanner, _ := testServerEhlo(t, nil)

	be.userErr = deltasmtp.ErrAuthRequired

	require.Equal(t, "530 5.7.0 Authentication required", send(t, c, scanner, "MAIL FROM:<root@nsa.gov>"))
}

func TestServer_anonymousUserOK(t *testing.T) {
	be, _, c, scanner, _ := testServerEhlo(t, nil)

	send(t, c, scanner, "MAIL FROM: root@nsa.gov")
	send(t, c, scanner, "RCPT TO:<root@gchq.gov.uk>")
	send(t, c, scanner, "DATA")
	expect(t, c, scanner, "Hey <3\r\n.", "250 ")

	require.Empty(t, be.messages)
	require.Len(t, be.anonmsgs, 1)
}

// syncBuffer is a bytes.Buffer safe for the concurrent writes of a logger.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// The debug log contains the commands, but not the credentials of AUTH.
func TestServerAuthNotLogged(t *testing.T) {
	var log syncBuffer
	logger := slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	_, _, c, scanner, _ := testServerEhlo(t, nil, server.WithLogger(logger))

	credentials := strings.TrimPrefix(authPlain, "AUTH PLAIN ")
	expect(t, c, scanner, "AUTH PLAIN "+credentials, "235 ")
	expect(t, c, scanner, "RSET", "250 ")
	require.Contains(t, log.String(), "AUTH PLAIN ...")
	require.NotContains(t, log.String(), credentials)

	_, _, c, scanner, _ = testServerEhlo(t, nil, server.WithLogger(logger))
	expect(t, c, scanner, "AUTH PLAIN", "334 ")
	expect(t, c, scanner, credentials, "235 ")
	require.NotContains(t, log.String(), credentials)
}

// AUTH has the mechanism and an optional initial response only (RFC 4954 section 4).
func TestServerAuthTooManyArgs(t *testing.T) {
	_, _, c, scanner, _ := testServerEhlo(t, nil)
	expect(t, c, scanner, authPlain+" extra", "501 5.5.4 ")
	expect(t, c, scanner, authPlain, "235 ")
}

// A client disconnecting without QUIT isn't an error of the server, it is
// logged at info level.
func TestServerDisconnectLoggedAsInfo(t *testing.T) {
	var log syncBuffer
	logger := slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelInfo}))
	be := &backend{closeErrors: make(chan error, 1)}
	_, _, c, _, _ := testServerEhlo(t, be, server.WithLogger(logger))

	_ = c.Close()
	require.ErrorIs(t, <-be.closeErrors, io.EOF)
	require.Contains(t, log.String(), `level=INFO msg="connection closed"`)
	require.NotContains(t, log.String(), "level=ERROR")
}
