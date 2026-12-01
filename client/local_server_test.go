package client_test

import (
	"context"
	"crypto/tls"
	"io"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/deltasmtp/client"
	"github.com/uponusolutions/deltasmtp/server"
	"github.com/uponusolutions/deltasmtp/tester"
)

type exampleBackend struct{ rejectRcpt bool }

func (b *exampleBackend) NewSession(ctx context.Context, _ *server.Conn) (context.Context, server.Session, error) {
	return ctx, &exampleSession{backend: b}, nil
}

type exampleSession struct {
	server.BaseSession

	backend *exampleBackend
}

func (s *exampleSession) Rcpt(context.Context, string, *deltasmtp.RcptOptions) error {
	if s.backend.rejectRcpt {
		return deltasmtp.NewStatus(550, deltasmtp.EnhancedCode{5, 1, 1}, "unknown").Err()
	}
	return nil
}

func (*exampleSession) Data(_ context.Context, _ *server.Envelope, r func() io.Reader) (string, error) {
	_, err := io.Copy(io.Discard, r())
	return "1234", err
}

// exampleServer starts a server for the examples and returns its address.
func exampleServer(t *testing.T, be *exampleBackend, opts ...server.Option) string {
	t.Helper()
	s := server.New(append([]server.Option{
		server.WithAddr("127.0.0.1:0"),
		server.WithBackend(be),
		server.WithLogger(slog.New(slog.DiscardHandler)),
	}, opts...)...)
	l, err := s.Listen()
	require.NoError(t, err)
	go func() { _ = s.Serve(context.Background(), l) }()
	t.Cleanup(func() { _ = s.Close() })
	return l.Addr().String()
}

// The code of ExampleClient and ExampleClient_pipelining sends a mail with
// and without PIPELINING and CHUNKING on the server.
func TestExamples(t *testing.T) {
	for _, tc := range []struct {
		name  string
		opts  []client.Option
		send  func(*client.Client) (*deltasmtp.Status, error)
		chunk bool
	}{
		{"Client", []client.Option{client.WithEnablePIPELINING(false)}, sendMail, false},
		{"ClientChunking", []client.Option{client.WithEnablePIPELINING(false)}, sendMail, true},
		{"Pipelining", nil, sendMailPipelined, false},
		{"PipeliningChunking", nil, sendMailPipelined, true},
		{"PipeliningDisabled", []client.Option{client.WithEnablePIPELINING(false)}, sendMailPipelined, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			addr := exampleServer(t, &exampleBackend{}, server.WithEnableCHUNKING(tc.chunk))
			c := client.New(tc.opts...)
			require.NoError(t, c.Dial(context.Background(), addr))
			status, err := tc.send(c)
			require.NoError(t, err)
			require.Contains(t, status.Text(), "1234")
			require.NoError(t, c.Quit())
		})
	}
}

// After a pipelined rejection the remaining replies are read, the connection
// stays usable.
func TestExamplePipeliningRejected(t *testing.T) {
	be := &exampleBackend{rejectRcpt: true}
	addr := exampleServer(t, be)
	c := client.New()
	require.NoError(t, c.Dial(context.Background(), addr))

	_, err := sendMailPipelined(c)
	require.Equal(t, 550, deltasmtp.StatusCode(err))
	require.True(t, c.Connected())
	require.NoError(t, c.Reset())
	require.NoError(t, c.Quit())
}

// An internationalized server name is verified as A-labels with TLS.
func TestStartTLSIDN(t *testing.T) {
	cert, err := tester.GenX509KeyPair("xn--bcher-kva.example")
	require.NoError(t, err)
	addr := exampleServer(t, &exampleBackend{}, server.WithTLSConfig(&tls.Config{Certificates: []tls.Certificate{cert}}))

	c := client.New()
	require.NoError(t, c.Dial(context.Background(), addr))
	defer func() { _ = c.Quit() }()
	var serverName string
	config := &tls.Config{
		InsecureSkipVerify: true, // the server name is checked by VerifyConnection
		VerifyConnection: func(cs tls.ConnectionState) error {
			serverName = cs.ServerName
			return cs.PeerCertificates[0].VerifyHostname(cs.ServerName)
		},
	}
	require.NoError(t, c.StartTLS(config, "bücher.example"))
	require.Equal(t, "xn--bcher-kva.example", serverName)
}
