package server_test

import (
	"bufio"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/uponusolutions/deltasmtp/server"
)

func TestServer_CommandTimeoutIdle(t *testing.T) {
	_, _, c, scanner := testServerGreeted(t, nil, server.WithCommandTimeout(100*time.Millisecond))

	time.Sleep(300 * time.Millisecond)

	requirePrefix(t, readReply(t, c, scanner), "421 4.4.2 ")
	require.False(t, scan(t, c, scanner), "expected connection to be closed, got: %q", scanner.Text())
}

// requireIdleTimeout waits for the idle timeout reply and checks that it took at
// least the timeout and at most 125% of it (lazy renewal), with some slack.
func requireIdleTimeout(t *testing.T, c net.Conn, scanner *bufio.Scanner, since time.Time, timeout time.Duration) {
	t.Helper()
	reply := readReply(t, c, scanner)
	elapsed := time.Since(since)
	requirePrefix(t, reply, "421 4.4.2 ")
	require.GreaterOrEqual(t, elapsed, timeout-10*time.Millisecond)
	require.Less(t, elapsed, timeout*5/4+100*time.Millisecond)
}

// The command deadline is renewed lazily, but waiting for a command always has at
// least the command timeout, also right after a renewal was skipped.
func TestServer_CommandTimeoutRenewed(t *testing.T) {
	const timeout = 400 * time.Millisecond
	_, _, c, scanner := testServerGreeted(t, nil, server.WithCommandTimeout(timeout))

	// 3.5 times the timeout in total
	for range 3 {
		time.Sleep(timeout / 5) // the renewal for this command is skipped
		expect(t, c, scanner, "NOOP", "250 ")

		time.Sleep(timeout * 19 / 20) // slow, but in time
		expect(t, c, scanner, "NOOP", "250 ")
	}

	requireIdleTimeout(t, c, scanner, time.Now(), timeout)
}

// The reply to a command gets a fresh deadline after the session handled it,
// a slow session doesn't let the write of the reply time out.
func TestServer_CommandTimeoutSlowSession(t *testing.T) {
	const timeout = 200 * time.Millisecond
	be := &backend{rcptDelay: 2 * timeout}
	_, _, c, scanner := testServerAuthenticated(t, be, server.WithCommandTimeout(timeout))

	expect(t, c, scanner, "MAIL FROM:<root@nsa.gov>", "250 ")
	expect(t, c, scanner, "RCPT TO:<root@gchq.gov.uk>", "250 ")
}

// After a transfer the command timeout starts fresh with the reply. The transfer is
// quick, so without a renewal the data deadline would stay active.
func TestServer_CommandTimeoutAfterData(t *testing.T) {
	const timeout = 400 * time.Millisecond
	_, _, c, scanner := testServerAuthenticated(t, nil,
		server.WithCommandTimeout(timeout), server.WithDataTimeout(10*time.Second))

	send(t, c, scanner, "MAIL FROM:<root@nsa.gov>")
	send(t, c, scanner, "RCPT TO:<root@gchq.gov.uk>")
	expect(t, c, scanner, "DATA", "354 ")
	expect(t, c, scanner, "From: root@nsa.gov\r\n\r\nHey\r\n.", "250 ")

	// not the data deadline of 10 seconds
	requireIdleTimeout(t, c, scanner, time.Now(), timeout)
}

// A client going silent in the middle of DATA is disconnected after the data timeout.
func TestServer_DataTimeoutStalled(t *testing.T) {
	_, _, c, scanner := testServerAuthenticated(t, nil, server.WithDataTimeout(100*time.Millisecond))

	send(t, c, scanner, "MAIL FROM:<root@nsa.gov>")
	send(t, c, scanner, "RCPT TO:<root@gchq.gov.uk>")
	send(t, c, scanner, "DATA")
	_, _ = io.WriteString(c, "From: root@nsa.gov\r\n\r\nonly a part")

	requirePrefix(t, readReply(t, c, scanner), "421 4.4.2 ")
}

// DATA uses the data timeout, a transfer taking longer than the read timeout must succeed.
func TestServer_CommandTimeoutSlowData(t *testing.T) {
	be, _, c, scanner := testServerAuthenticated(t, nil, server.WithCommandTimeout(150*time.Millisecond))

	send(t, c, scanner, "MAIL FROM:<root@nsa.gov>")
	send(t, c, scanner, "RCPT TO:<root@gchq.gov.uk>")
	expect(t, c, scanner, "DATA", "354 ")

	_, _ = io.WriteString(c, "From: root@nsa.gov\r\n\r\n")
	for range 6 {
		time.Sleep(50 * time.Millisecond)
		_, _ = io.WriteString(c, "slow line\r\n")
	}
	expect(t, c, scanner, ".", "250 ")
	require.Len(t, be.messages, 1)
}

// The data timeout limits the whole DATA transfer, even if the client keeps sending.
func TestServer_DataTimeoutWholeTransfer(t *testing.T) {
	_, _, c, scanner := testServerAuthenticated(t, nil, server.WithDataTimeout(150*time.Millisecond))

	send(t, c, scanner, "MAIL FROM:<root@nsa.gov>")
	send(t, c, scanner, "RCPT TO:<root@gchq.gov.uk>")
	send(t, c, scanner, "DATA")

	_, _ = io.WriteString(c, "From: root@nsa.gov\r\n\r\n")
	for range 6 {
		time.Sleep(50 * time.Millisecond)
		_, _ = io.WriteString(c, "slow line\r\n")
	}
	expect(t, c, scanner, ".", "421 4.4.2 ")
}

// After a transfer the data deadline must not stay active, even if the read timeout is disabled.
func TestServer_DataTimeoutClearedAfterTransfer(t *testing.T) {
	_, _, c, scanner := testServerAuthenticated(t, nil,
		server.WithCommandTimeout(0), server.WithDataTimeout(100*time.Millisecond))

	send(t, c, scanner, "MAIL FROM:<root@nsa.gov>")
	send(t, c, scanner, "RCPT TO:<root@gchq.gov.uk>")
	send(t, c, scanner, "DATA")
	expect(t, c, scanner, "From: root@nsa.gov\r\n\r\nHey\r\n.", "250 ")

	time.Sleep(200 * time.Millisecond)

	expect(t, c, scanner, "NOOP", "250 ")
}

// A client that sends commands but never reads the replies is disconnected after the command timeout.
func TestServer_CommandTimeoutUnreadReplies(t *testing.T) {
	_, _, c, _ := testServerGreeted(t, nil, server.WithCommandTimeout(100*time.Millisecond))

	noops := strings.Repeat("NOOP\r\n", 1000)
	stop := time.Now().Add(5 * time.Second)
	for time.Now().Before(stop) {
		_ = c.SetWriteDeadline(time.Now().Add(100 * time.Millisecond))
		_, err := io.WriteString(c, noops)
		var netErr net.Error
		if err != nil && (!errors.As(err, &netErr) || !netErr.Timeout()) {
			return // connection closed by the server
		}
	}
	t.Fatal("Expected the command timeout to close the connection")
}
