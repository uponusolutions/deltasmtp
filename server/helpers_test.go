package server_test

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/deltasmtp/server"
	"github.com/uponusolutions/deltasmtp/tester"
	"github.com/uponusolutions/go-sasl"
)

type message struct {
	From     string
	To       []string
	RcptOpts []*deltasmtp.RcptOptions
	Data     []byte
	Opts     *deltasmtp.MailOptions
}

type backend struct {
	authDisabled bool
	clientTls    bool

	messages []*message
	anonmsgs []*message

	// Errors returned by Data method.
	dataErrors chan error

	// Error that will be returned by Data method.
	dataErr error

	// Errors returned by the Data method without opening the reader, one per
	// message; a nil error accepts the message. Set it before the session
	// starts, it is read by the server.
	dataErrQueue []error

	panicOnMail bool
	userErr     error

	// If set, Data opens the reader and returns this error without reading.
	rejectAfterOpen error

	// If set, Data ignores read errors and accepts the (truncated) message.
	swallowDataErr bool

	// If set, Data returns it instead of a read error.
	replaceDataErr error

	// Returned by Session.Reset.
	resetErr error

	// Returned by Data for an accepted message.
	queueID string

	// If set, gets the upgrade argument of every Session.Reset.
	resets chan bool

	// If set, Data accepts without opening the reader.
	acceptUnread bool

	// If set, Session.Close panics.
	panicOnClose bool

	// If set, Session.Logger panics.
	panicOnLogger bool

	// If set, AuthMechanisms offers none without TLS.
	authTLSOnly bool

	// How long Rcpt takes.
	rcptDelay time.Duration

	// Returned by Verify.
	verifyStatus *deltasmtp.Status
	verifyErr    error

	// Errors passed to Session.Close.
	closeErrors chan error
}

func (be *backend) NewSession(ctx context.Context, c *server.Conn) (context.Context, server.Session, error) {
	return ctx, &session{backend: be, conn: c}, nil
}

type session struct {
	backend *backend
	conn    *server.Conn
}

func (s *session) AuthMechanisms(_ context.Context) []string {
	if s.backend.authDisabled {
		return nil
	}
	if _, isTLS := s.conn.TLSConnectionState(); s.backend.authTLSOnly && !isTLS {
		return nil
	}
	return []string{sasl.Plain}
}

func (s *session) Auth(_ context.Context, _ string) (sasl.Server, error) {
	if s.backend.authDisabled {
		return nil, nil
	}
	return sasl.NewPlainServer(func(identity, username, password string) error {
		if identity != "" && identity != username {
			return errors.New("Invalid identity")
		}
		if username != "username" || password != "password" {
			return errors.New("Invalid username or password")
		}
		return nil
	}), nil
}

func (s *session) Reset(ctx context.Context, upgrade bool) (context.Context, error) {
	if s.backend.resets != nil {
		s.backend.resets <- upgrade
	}
	return ctx, s.backend.resetErr
}

func (s *session) Logger(context.Context) *slog.Logger {
	if s.backend.panicOnLogger {
		panic("logger boom")
	}
	return nil
}

func (s *session) Close(_ context.Context, err error) {
	if s.backend.panicOnClose {
		panic("close boom")
	}
	if s.backend.closeErrors != nil {
		s.backend.closeErrors <- err
	}
}

func (s *session) Verify(_ context.Context, _ string, _ *deltasmtp.VrfyOptions) (*deltasmtp.Status, error) {
	return s.backend.verifyStatus, s.backend.verifyErr
}

func (s *session) Mail(context.Context, string, *deltasmtp.MailOptions) error {
	if s.backend.userErr != nil {
		return s.backend.userErr
	}
	if s.backend.panicOnMail {
		panic("Everything is on fire!")
	}
	return nil
}

func (s *session) Rcpt(context.Context, string, *deltasmtp.RcptOptions) error {
	time.Sleep(s.backend.rcptDelay)
	return nil
}

func (s *session) Data(_ context.Context, env *server.Envelope, r func() io.Reader) (string, error) {
	if len(s.backend.dataErrQueue) > 0 {
		err := s.backend.dataErrQueue[0]
		s.backend.dataErrQueue = s.backend.dataErrQueue[1:]
		if err != nil {
			return "", err
		}
	}
	if s.backend.acceptUnread {
		return "never-read", nil
	}
	if s.backend.dataErr != nil {
		err := s.backend.dataErr
		if s.backend.dataErrors != nil {
			s.backend.dataErrors <- err
		}
		return "", err
	}
	if s.backend.rejectAfterOpen != nil {
		_ = r()
		return "", s.backend.rejectAfterOpen
	}
	b, err := io.ReadAll(r())
	if err != nil && s.backend.replaceDataErr != nil {
		err = s.backend.replaceDataErr
	}
	if err != nil && !s.backend.swallowDataErr {
		if s.backend.dataErrors != nil {
			s.backend.dataErrors <- err
		}
		return "", err
	}
	msg := &message{From: env.From, Opts: env.MailOptions, Data: b}
	for _, rcpt := range env.Rcpts { // env is only valid during Data
		msg.To = append(msg.To, rcpt.To)
		msg.RcptOpts = append(msg.RcptOpts, rcpt.Options)
	}
	if !s.conn.Authenticated() {
		s.backend.anonmsgs = append(s.backend.anonmsgs, msg)
	} else {
		s.backend.messages = append(s.backend.messages, msg)
	}
	if s.backend.dataErrors != nil {
		s.backend.dataErrors <- nil
	}

	return s.backend.queueID, nil
}

type failingListener struct {
	c      chan error
	closed bool
	mu     sync.Mutex
}

func newFailingListener() *failingListener {
	return &failingListener{c: make(chan error)}
}

func (l *failingListener) Send(err error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if !l.closed {
		l.c <- err
	}
}

func (l *failingListener) Accept() (net.Conn, error) {
	return nil, <-l.c
}

func (l *failingListener) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()

	if !l.closed {
		close(l.c)
		l.closed = true
	}
	return nil
}

func (*failingListener) Addr() net.Addr {
	return &net.TCPAddr{
		IP:   net.ParseIP("127.0.0.1"),
		Port: 12345,
	}
}

type mockError struct {
	msg     string
	timeout bool
}

func newMockError(msg string, temporary bool) *mockError {
	return &mockError{
		msg:     msg,
		timeout: temporary,
	}
}

func (m *mockError) Error() string { return m.msg }

func (m *mockError) String() string { return m.msg }

func (m *mockError) Timeout() bool { return m.timeout }

func (*mockError) Temporary() bool { return false }

// testServer starts a server on a random port and connects to it. The
// connection and the server are closed at the end of the test.
func testServer(t *testing.T, bei *backend, opts ...server.Option) (be *backend, s *server.Server, c net.Conn, scanner *bufio.Scanner) {
	t.Helper()
	be = bei
	if be == nil {
		be = new(backend)
	}

	s = server.New(append([]server.Option{
		server.WithAddr("127.0.0.1:0"),
		server.WithBackend(be),
		server.WithHostname("localhost"),
		// every closed test connection is logged, a test checking the log sets its own
		server.WithLogger(slog.New(slog.DiscardHandler)),
	}, opts...)...)

	l, err := s.Listen()
	require.NoError(t, err)

	go func(s *server.Server) {
		_ = s.Serve(context.Background(), l)
	}(s)

	if be.clientTls {
		c, err = tls.Dial("tcp", l.Addr().String(), &tls.Config{InsecureSkipVerify: true})
	} else {
		c, err = net.Dial("tcp", l.Addr().String())
	}
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = c.Close()
		_ = s.Close()
	})

	return be, s, c, bufio.NewScanner(c)
}

func testServerGreeted(t *testing.T, bei *backend, opts ...server.Option) (be *backend, s *server.Server, c net.Conn, scanner *bufio.Scanner) {
	t.Helper()
	be, s, c, scanner = testServer(t, bei, opts...)
	require.Equal(t, "220 localhost ESMTP Service Ready", readReply(t, c, scanner))
	return be, s, c, scanner
}

//nolint:revive // function-result-limit: test helper returning everything a test needs.
func testServerEhlo(t *testing.T, bei *backend, opts ...server.Option) (be *backend, s *server.Server, c net.Conn, scanner *bufio.Scanner, caps map[string]bool) {
	t.Helper()
	be, s, c, scanner = testServerGreeted(t, bei, opts...)
	require.Equal(t, "250-localhost greets localhost", send(t, c, scanner, "EHLO localhost"))
	caps = readCaps(t, c, scanner)
	require.True(t, caps["PIPELINING"], "missing capability PIPELINING")
	require.True(t, caps["8BITMIME"], "missing capability 8BITMIME")
	return be, s, c, scanner, caps
}

func testServerAuthenticated(t *testing.T, bei *backend, opts ...server.Option) (be *backend, s *server.Server, c net.Conn, scanner *bufio.Scanner) {
	t.Helper()
	be, s, c, scanner, caps := testServerEhlo(t, bei, opts...)
	require.True(t, caps["AUTH PLAIN"], "AUTH PLAIN capability is missing when auth is enabled")

	require.Equal(t, "334 ", send(t, c, scanner, "AUTH PLAIN"))
	expect(t, c, scanner, "AHVzZXJuYW1lAHBhc3N3b3Jk", "235 ")

	return be, s, c, scanner
}

// readCaps reads the remaining lines of a multiline 250 EHLO reply and returns them as capability set.
func readCaps(t *testing.T, c net.Conn, scanner *bufio.Scanner) map[string]bool {
	t.Helper()
	caps := make(map[string]bool)
	for {
		line := readReply(t, c, scanner)
		if after, ok := strings.CutPrefix(line, "250 "); ok {
			caps[after] = true
			return caps
		}
		after, ok := strings.CutPrefix(line, "250-")
		require.True(t, ok, "invalid capability response: %q", line)
		caps[after] = true
	}
}

func scanOk(t *testing.T, c net.Conn, scanner *bufio.Scanner) {
	t.Helper()
	if !scan(t, c, scanner) {
		require.NoError(t, scanner.Err(), "failed to read reply")
		require.FailNow(t, "server closed the connection while a reply was expected")
	}
}

func scan(t *testing.T, c net.Conn, scanner *bufio.Scanner) bool {
	t.Helper()
	require.NoError(t, c.SetReadDeadline(time.Now().Add(5*time.Second)))
	defer func() { _ = c.SetReadDeadline(time.Time{}) }()
	return scanner.Scan()
}

func readReply(t *testing.T, c net.Conn, scanner *bufio.Scanner) string {
	t.Helper()
	scanOk(t, c, scanner)
	return scanner.Text()
}

// send writes cmd terminated by CRLF and returns the next reply line.
func send(t *testing.T, c net.Conn, scanner *bufio.Scanner, cmd string) string {
	t.Helper()
	_, _ = io.WriteString(c, cmd+"\r\n")
	return readReply(t, c, scanner)
}

// expect sends cmd and requires the reply line to start with prefix.
func expect(t *testing.T, c net.Conn, scanner *bufio.Scanner, cmd, prefix string) {
	t.Helper()
	requirePrefix(t, send(t, c, scanner, cmd), prefix)
}

// requirePrefix requires reply to start with prefix.
func requirePrefix(t *testing.T, reply, prefix string) {
	t.Helper()
	require.True(t, strings.HasPrefix(reply, prefix), "expected reply starting with %q, got %q", prefix, reply)
}

const authPlain = "AUTH PLAIN AHVzZXJuYW1lAHBhc3N3b3Jk"

// tlsConfig returns a server TLS config with a certificate for localhost.
func tlsConfig(t *testing.T) *tls.Config {
	t.Helper()
	cert, err := tester.GenX509KeyPair("localhost")
	require.NoError(t, err)
	return &tls.Config{Certificates: []tls.Certificate{cert}}
}

// ehlo sends EHLO and reads the complete multiline reply.
func ehlo(t *testing.T, c net.Conn, scanner *bufio.Scanner) {
	t.Helper()
	requirePrefix(t, send(t, c, scanner, "EHLO localhost"), "250-")
	readCaps(t, c, scanner)
}
