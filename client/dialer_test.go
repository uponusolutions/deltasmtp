package client

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/uponusolutions/deltasmtp/tester"
)

// dialCall is a call of a recording Dialer.
type dialCall struct{ network, address string }

// recordingDialer returns a Dialer recording its calls and returning the
// connections of open, and the recorded calls.
func recordingDialer(open func(ctx context.Context) (net.Conn, error)) (Dialer, func() []dialCall) {
	var mu sync.Mutex
	var calls []dialCall
	dialer := func(ctx context.Context, network, address string) (net.Conn, error) {
		mu.Lock()
		calls = append(calls, dialCall{network, address})
		mu.Unlock()
		return open(ctx)
	}
	return dialer, func() []dialCall {
		mu.Lock()
		defer mu.Unlock()
		return append([]dialCall(nil), calls...)
	}
}

// serveGreeting greets on conn and answers EHLO, then QUIT, until conn is closed.
func serveGreeting(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	r := bufio.NewReader(conn)
	_, _ = conn.Write([]byte("220 mx.example.org ESMTP\r\n"))
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		if len(line) >= 4 && line[:4] == "QUIT" {
			_, _ = conn.Write([]byte("221 bye\r\n"))
			return
		}
		_, _ = conn.Write([]byte("250 mx.example.org\r\n"))
	}
}

// The dialer opens the connection to the server, ServerAddress is the server
// (not e.g. a proxy) and an internationalized host is dialed as A-labels.
func TestWithDialer(t *testing.T) {
	dialer, calls := recordingDialer(func(context.Context) (net.Conn, error) {
		client, server := net.Pipe()
		go serveGreeting(server)
		return client, nil
	})
	c := New(WithDialer(dialer))

	require.NoError(t, c.Dial(t.Context(), "mx.bücher.de:25"))
	require.Equal(t, "mx.xn--bcher-kva.de:25", c.ServerAddress())
	require.Equal(t, "mx.example.org", c.ServerName())
	require.NoError(t, c.Quit())

	require.Equal(t, []dialCall{{"tcp", "mx.xn--bcher-kva.de:25"}}, calls())
}

// The dial timeout reaches the dialer through its context.
func TestWithDialer_Timeout(t *testing.T) {
	dialer, _ := recordingDialer(func(ctx context.Context) (net.Conn, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	c := New(WithDialer(dialer), WithDialTimeout(50*time.Millisecond))

	start := time.Now()
	err := c.Dial(t.Context(), "mx.example.org:25")
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Less(t, time.Since(start), 5*time.Second)
	require.False(t, c.Connected())
}

// An error of the dialer is returned, nothing is connected.
func TestWithDialer_Error(t *testing.T) {
	errProxy := errors.New("proxy refused")
	dialer, _ := recordingDialer(func(context.Context) (net.Conn, error) { return nil, errProxy })
	c := New(WithDialer(dialer))

	require.ErrorIs(t, c.Dial(t.Context(), "mx.example.org:25"), errProxy)
	require.False(t, c.Connected())
}

// DialTLS runs the handshake on the connection of the dialer, the server name
// to verify is the host of the address.
func TestWithDialer_DialTLS(t *testing.T) {
	keypair, err := tester.GenX509KeyPair("mx.example.org")
	require.NoError(t, err)
	leaf, err := x509.ParseCertificate(keypair.Certificate[0])
	require.NoError(t, err)
	roots := x509.NewCertPool()
	roots.AddCert(leaf)

	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	tl := tls.NewListener(l, &tls.Config{Certificates: []tls.Certificate{keypair}})
	go func() {
		for {
			conn, err := tl.Accept()
			if err != nil {
				return
			}
			go serveGreeting(conn)
		}
	}()

	var d net.Dialer
	dialer, calls := recordingDialer(func(ctx context.Context) (net.Conn, error) {
		return d.DialContext(ctx, "tcp", l.Addr().String()) // e.g. through a proxy
	})
	c := New(WithDialer(dialer))

	config := &tls.Config{RootCAs: roots}
	require.NoError(t, c.DialTLS(t.Context(), config, "mx.example.org:465"))
	state, ok := c.TLSConnectionState()
	require.True(t, ok)
	require.Equal(t, "mx.example.org", state.ServerName)
	require.Empty(t, config.ServerName, "the config of the caller isn't modified")
	require.Equal(t, "mx.example.org:465", c.ServerAddress())
	require.NoError(t, c.Quit())
	require.Equal(t, []dialCall{{"tcp", "mx.example.org:465"}}, calls())
}

// A peer that never answers the TLS hello fails DialTLS after the TLS handshake
// timeout, the connection of the dialer is closed.
func TestWithDialer_HandshakeTimeout(t *testing.T) {
	closed := make(chan struct{})
	dialer, _ := recordingDialer(func(context.Context) (net.Conn, error) {
		client, server := net.Pipe()
		go func() {
			defer close(closed)
			_, _ = server.Read(make([]byte, 4096)) // the hello, never answered
			_, _ = server.Read(make([]byte, 1))    // returns once the client closes it
			_ = server.Close()
		}()
		return client, nil
	})
	c := New(WithDialer(dialer), WithTLSHandshakeTimeout(50*time.Millisecond))

	start := time.Now()
	err := c.DialTLS(t.Context(), &tls.Config{ServerName: "mx.example.org"}, "mx.example.org:465")
	require.Error(t, err)
	var netErr net.Error
	require.ErrorAs(t, err, &netErr)
	require.True(t, netErr.Timeout(), "%v", err)
	require.Less(t, time.Since(start), 5*time.Second)
	require.False(t, c.Connected())

	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("the connection of the dialer wasn't closed")
	}
}
