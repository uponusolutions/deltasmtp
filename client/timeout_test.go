package client

import (
	"bufio"
	"context"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// timeoutServer greets, answers EHLO with ext and every following line up to n with 250,
// then hands the connection to stall.
func timeoutServer(t *testing.T, ext string, n int, stall func(c net.Conn, r *bufio.Reader)) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }()
		r := bufio.NewReader(c)
		_, _ = io.WriteString(c, "220 localhost ESMTP\r\n")
		_, _ = r.ReadString('\n')
		_, _ = io.WriteString(c, "250-localhost\r\n250 "+ext+"\r\n")
		for range n {
			_, _ = r.ReadString('\n')
			_, _ = io.WriteString(c, "250 ok\r\n")
		}
		stall(c, r)
	}()
	return l.Addr().String()
}

// startData answers DATA with 354.
func startData(c net.Conn, r *bufio.Reader) {
	_, _ = r.ReadString('\n')
	_, _ = io.WriteString(c, "354 go ahead\r\n")
}

// readData reads the message content up to the final dot.
func readData(r *bufio.Reader) {
	for {
		line, err := r.ReadString('\n')
		if err != nil || line == ".\r\n" {
			return
		}
	}
}

// startTransaction dials addr and sends MAIL and RCPT.
func startTransaction(t *testing.T, c *Client, addr string) {
	t.Helper()
	require.NoError(t, c.Dial(context.Background(), addr))
	require.NoError(t, c.Mail("a@example.org", nil))
	require.NoError(t, c.Rcpt("b@example.org", nil))
}

// sendData sends a short message with DATA.
func sendData(t *testing.T, c *Client) {
	t.Helper()
	w, err := c.Data()
	require.NoError(t, err)
	_, err = w.Write([]byte("Subject: test\r\n\r\nHey\r\n"))
	require.NoError(t, err)
	require.NoError(t, w.Close())
}

// requireTimeout requires err to be a network timeout.
func requireTimeout(t *testing.T, err error) {
	t.Helper()
	var netErr net.Error
	require.ErrorAs(t, err, &netErr)
	require.True(t, netErr.Timeout())
}

// The command deadline is renewed lazily, but every command still has at least the
// command timeout, also right after a renewal was skipped. A reply that never comes
// fails after at most 125% of the timeout.
func TestClientCommandTimeoutRenewed(t *testing.T) {
	const timeout = 400 * time.Millisecond
	addr := timeoutServer(t, "8BITMIME", 0, func(c net.Conn, r *bufio.Reader) {
		for range 3 {
			_, _ = r.ReadString('\n')
			time.Sleep(timeout / 5)
			_, _ = io.WriteString(c, "250 ok\r\n")
			_, _ = r.ReadString('\n')     // the renewal for this command is skipped
			time.Sleep(timeout * 19 / 20) // slow, but in time
			_, _ = io.WriteString(c, "250 ok\r\n")
		}
		_, _ = io.Copy(io.Discard, r) // read, never reply
	})
	c := New(WithCommandTimeout(timeout))
	require.NoError(t, c.Dial(context.Background(), addr))

	// 3.5 times the timeout in total
	for range 6 {
		require.NoError(t, c.Noop())
	}

	start := time.Now()
	err := c.Noop()
	elapsed := time.Since(start)
	requireTimeout(t, err)
	require.GreaterOrEqual(t, elapsed, timeout)
	require.Less(t, elapsed, timeout*5/4+100*time.Millisecond)
}

// A server that never completes the TLS handshake of DialTLS fails it after the
// TLS handshake timeout, not the dial timeout.
func TestClientTLSHandshakeTimeoutDialTLS(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		c, err := l.Accept()
		if err == nil {
			defer func() { _ = c.Close() }()
			_, _ = io.Copy(io.Discard, c) // read, never answer
		}
	}()

	c := New(WithTLSHandshakeTimeout(100 * time.Millisecond))
	start := time.Now()
	err = c.DialTLS(context.Background(), nil, l.Addr().String())
	requireTimeout(t, err)
	require.Less(t, time.Since(start), 3*time.Second)
	require.False(t, c.Connected())
}

// A zero timeout disables the timeout instead of failing at once.
func TestClientZeroTimeouts(t *testing.T) {
	addr := timeoutServer(t, "8BITMIME", 1, func(net.Conn, *bufio.Reader) {})
	c := New(WithCommandTimeout(0), WithDataTimeout(0))
	require.NoError(t, c.Dial(context.Background(), addr))
	require.NoError(t, c.Noop())
	require.NoError(t, c.Close())
}

// A server that stops reading the message content doesn't block the client forever.
func TestClientDataTimeoutDataWrite(t *testing.T) {
	addr := timeoutServer(t, "8BITMIME", 2, func(c net.Conn, r *bufio.Reader) {
		startData(c, r)
		time.Sleep(5 * time.Second) // stop reading
	})
	c := New(WithDataTimeout(100 * time.Millisecond))
	startTransaction(t, c, addr)
	w, err := c.Data()
	require.NoError(t, err)

	line := []byte(strings.Repeat("a", 1022) + "\r\n")
	start := time.Now()
	for err == nil {
		_, err = w.Write(line)
	}
	requireTimeout(t, err)
	require.Less(t, time.Since(start), 3*time.Second)
	require.False(t, c.Connected(), "a partly sent message must close the connection")
}

// A server that never replies to a BDAT chunk doesn't block the client forever.
func TestClientDataTimeoutBdatReply(t *testing.T) {
	addr := timeoutServer(t, "CHUNKING", 2, func(_ net.Conn, r *bufio.Reader) {
		_, _ = io.Copy(io.Discard, r) // read, never reply
	})
	c := New(WithDataTimeout(100*time.Millisecond), WithChunkingBufferSize(0))
	startTransaction(t, c, addr)
	w, err := c.Bdat(0)
	require.NoError(t, err)

	start := time.Now()
	_, err = w.Write([]byte("Subject: test\r\n"))
	requireTimeout(t, err)
	require.Less(t, time.Since(start), 3*time.Second)
	require.False(t, c.Connected())
}

// The data timeout covers the whole transfer, not single writes. This includes
// writes through ReadFrom, as done by the mailer.
func TestClientDataTimeoutWholeTransfer(t *testing.T) {
	addr := timeoutServer(t, "8BITMIME", 2, func(c net.Conn, r *bufio.Reader) {
		startData(c, r)
		_, _ = io.Copy(io.Discard, r) // read, never reply
	})
	c := New(WithDataTimeout(150 * time.Millisecond))
	startTransaction(t, c, addr)
	w, err := c.Data()
	require.NoError(t, err)

	for range 6 {
		time.Sleep(50 * time.Millisecond)
		_, err = w.ReadFrom(strings.NewReader("slow line\r\n"))
		require.NoError(t, err) // buffered
	}
	requireTimeout(t, w.Close())
	require.False(t, c.Connected())
}

// After a transfer the data deadline must not stay active, even if the command timeout is disabled.
func TestClientDataTimeoutClearedAfterTransfer(t *testing.T) {
	addr := timeoutServer(t, "8BITMIME", 2, func(c net.Conn, r *bufio.Reader) {
		startData(c, r)
		readData(r)
		_, _ = io.WriteString(c, "250 queued\r\n")
		_, _ = r.ReadString('\n')
		_, _ = io.WriteString(c, "250 ok\r\n")
	})
	c := New(WithCommandTimeout(0), WithDataTimeout(100*time.Millisecond))
	startTransaction(t, c, addr)
	sendData(t, c)

	time.Sleep(200 * time.Millisecond)
	require.NoError(t, c.Noop())
}

// After a quick transfer the next command gets the command timeout again, not the
// rest of the data deadline.
func TestClientCommandTimeoutAfterTransfer(t *testing.T) {
	addr := timeoutServer(t, "8BITMIME", 2, func(c net.Conn, r *bufio.Reader) {
		startData(c, r)
		readData(r)
		_, _ = io.WriteString(c, "250 queued\r\n")
		_, _ = r.ReadString('\n')
		time.Sleep(200 * time.Millisecond) // after the data deadline
		_, _ = io.WriteString(c, "250 ok\r\n")
	})
	c := New(WithCommandTimeout(time.Minute), WithDataTimeout(100*time.Millisecond))
	startTransaction(t, c, addr)
	sendData(t, c)

	require.NoError(t, c.Noop())
}

func TestClientDefaultTimeouts(t *testing.T) {
	cfg := DefaultConfig()
	require.Equal(t, 5*time.Minute, cfg.commandTimeout)
	require.Equal(t, 12*time.Minute, cfg.dataTimeout)
	require.Equal(t, 30*time.Second, cfg.tlsHandshakeTimeout)
	require.Equal(t, 30*time.Second, cfg.dialTimeout)
}

// Dial is bound to ctx up to the EHLO reply: a server that never greets doesn't
// block until the command timeout.
func TestClientDialContextGreeting(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { _ = conn.Close() }) // never greets
		}
	}()

	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	c := New(WithCommandTimeout(time.Minute))
	start := time.Now()
	err = c.Dial(ctx, l.Addr().String())
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Less(t, time.Since(start), 10*time.Second)
	require.False(t, c.Connected())
}
