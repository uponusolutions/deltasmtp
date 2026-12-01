package server_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/deltasmtp/server"
)

func TestServerAcceptErrorHandling(t *testing.T) {
	errorLog := bytes.NewBuffer(nil)
	logger := slog.New(slog.NewTextHandler(errorLog, nil))

	be := new(backend)
	s := server.New(
		server.WithBackend(be),
		server.WithLogger(logger),
	)

	l := newFailingListener()
	done := make(chan error, 1)
	go func() {
		done <- s.Serve(context.Background(), l)
		_ = l.Close()
	}()

	temporaryError := newMockError("temporary mock error", true)
	l.Send(temporaryError)
	permanentError := newMockError("permanent mock error", false)
	l.Send(permanentError)

	// Serve returns nil instead if the server is closed before it handles the error.
	require.ErrorIs(t, <-done, permanentError)
	_ = s.Close()
	require.Contains(t, errorLog.String(), temporaryError.String())
}

// Running out of file descriptors or an aborted connection is temporary, Serve
// keeps accepting (like net/http) instead of stopping for good.
func TestServerAcceptRetriesResourceErrors(t *testing.T) {
	s := server.New(server.WithBackend(new(backend)), server.WithLogger(slog.New(slog.DiscardHandler)))

	l := newFailingListener()
	done := make(chan error, 1)
	go func() {
		done <- s.Serve(context.Background(), l)
		_ = l.Close()
	}()

	permanentError := newMockError("permanent mock error", false)
	// In a goroutine: a Serve stopping early fails the test instead of blocking Send.
	go func() {
		for _, errno := range []syscall.Errno{syscall.EMFILE, syscall.ENFILE, syscall.ECONNABORTED} {
			l.Send(&net.OpError{Op: "accept", Net: "tcp", Err: os.NewSyscallError("accept", errno)})
		}
		l.Send(permanentError)
	}()

	require.ErrorIs(t, <-done, permanentError)
	_ = s.Close()
}

func TestServerPanicRecover(t *testing.T) {
	be, _, c, scanner := testServerAuthenticated(t, nil,
		// Don't log panic in tests to not confuse people who run 'go test'.
		server.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))),
	)

	be.panicOnMail = true

	expect(t, c, scanner, "MAIL FROM:<alice@wonderland.book>", "421 ")
}

// A panic of Session.Logger is recovered like any panic of the session, the
// logger of the server logs it.
func TestServerPanicRecoverLogger(t *testing.T) {
	var log bytes.Buffer
	be, s, c, scanner := testServerGreeted(t, nil, server.WithLogger(slog.New(slog.NewTextHandler(&log, nil))))
	be.panicOnLogger = true

	expect(t, c, scanner, "NOOP", "421 ")
	requireClosedWithin(t, c, 5*time.Second)
	require.NoError(t, s.Shutdown(context.Background())) // waits for the connection
	require.Contains(t, log.String(), "logger boom")
}

// A panic of Session.Close while recovering a panic is recovered too.
func TestServerPanicRecoverClose(t *testing.T) {
	var log bytes.Buffer
	be, s, c, scanner := testServerAuthenticated(t, &backend{panicOnClose: true},
		server.WithLogger(slog.New(slog.NewTextHandler(&log, nil))))
	be.panicOnMail = true

	expect(t, c, scanner, "MAIL FROM:<alice@wonderland.book>", "421 ")
	requireClosedWithin(t, c, 5*time.Second)
	require.NoError(t, s.Shutdown(context.Background()))
	require.Contains(t, log.String(), "Everything is on fire!")
	require.Contains(t, log.String(), "close boom")
}

func TestServerShutdown(t *testing.T) {
	_, s, c, _ := testServerGreeted(t, nil)

	ctx := context.Background()
	errChan := make(chan error)
	go func() {
		defer close(errChan)

		errChan <- s.Shutdown(ctx)
		errChan <- s.Shutdown(ctx)
	}()

	select {
	case err := <-errChan:
		t.Fatal("Expected no err because conn is open:", err)
	default:
		_ = c.Close()
	}

	require.NoError(t, <-errChan)
	require.ErrorIs(t, <-errChan, server.ErrServerClosed)
}

// The default line limit is 12288 bytes without CRLF, the exact boundary.
func TestServer_DefaultMaxLineLength(t *testing.T) {
	_, _, c, scanner := testServerAuthenticated(t, nil)
	expect(t, c, scanner, "NOOP "+strings.Repeat("a", 12288-5), "250 ")

	_, _, c, scanner = testServerAuthenticated(t, nil)
	expect(t, c, scanner, "NOOP "+strings.Repeat("a", 12288-4), "500 5.4.0 ")
}

func TestServer_DefaultMaxMessageBytes(t *testing.T) {
	_, _, _, _, caps := testServerEhlo(t, nil)

	require.Contains(t, caps, "SIZE "+strconv.Itoa(32<<20))
}

// RFC 9422: MAILMAX and RCPTMAX are advertised with their defaults.
func TestServer_DefaultLimits(t *testing.T) {
	_, _, _, _, caps := testServerEhlo(t, nil)

	require.Contains(t, caps, "LIMITS MAILMAX=1000 RCPTMAX=1000")
}

// minimalSession implements only the required Session methods.
type minimalSession struct{}

func (minimalSession) Reset(ctx context.Context, _ bool) (context.Context, error) { return ctx, nil }

func (minimalSession) Close(_ context.Context, _ error) {}

func (minimalSession) Mail(_ context.Context, _ string, _ *deltasmtp.MailOptions) error { return nil }

func (minimalSession) Rcpt(_ context.Context, _ string, _ *deltasmtp.RcptOptions) error { return nil }

func (minimalSession) Data(_ context.Context, _ *server.Envelope, r func() io.Reader) (string, error) {
	_, err := io.Copy(io.Discard, r())
	return "", err
}

// A session without the optional interfaces offers no AUTH and answers VRFY with 252.
func TestServerSessionDefaults(t *testing.T) {
	be := server.BackendFunc(func(ctx context.Context, _ *server.Conn) (context.Context, server.Session, error) {
		return ctx, minimalSession{}, nil
	})
	_, _, c, scanner := testServerGreeted(t, nil, server.WithBackend(be))

	require.Equal(t, "250-localhost greets localhost", send(t, c, scanner, "EHLO localhost"))
	for capability := range readCaps(t, c, scanner) {
		require.False(t, strings.HasPrefix(capability, "AUTH"), "unexpected capability %q", capability)
	}
	expect(t, c, scanner, "AUTH PLAIN", "502 ")
	expect(t, c, scanner, "VRFY <a@example.com>", "252 ")
}

// Close closes the connections even after Shutdown.
func TestServerCloseAfterShutdown(t *testing.T) {
	_, s, c, scanner := testServerGreeted(t, nil)

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	require.ErrorIs(t, s.Shutdown(ctx), context.DeadlineExceeded) // the connection is still open

	require.ErrorIs(t, s.Close(), server.ErrServerClosed)
	_, _ = io.WriteString(c, "NOOP\r\n")
	require.False(t, scanner.Scan(), "connection not closed")
}

// Close and Shutdown may run concurrently, only one of them closes the server
// (closing it twice panicked).
func TestServerConcurrentCloseShutdown(t *testing.T) {
	for range 1000 {
		s := server.New(server.WithBackend(new(backend)))
		var wg sync.WaitGroup
		start := make(chan struct{})
		errs := make(chan error, 2)
		wg.Go(func() { <-start; errs <- s.Close() })
		wg.Go(func() { <-start; errs <- s.Shutdown(context.Background()) })
		close(start)
		wg.Wait()
		close(errs)

		closed := 0
		for err := range errs {
			if errors.Is(err, server.ErrServerClosed) {
				closed++
			} else {
				require.NoError(t, err)
			}
		}
		require.Equal(t, 1, closed)
	}
}

// Serve without a backend returns an error at once instead of failing every
// connection, and closes the listener.
func TestServerServeWithoutBackend(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	require.ErrorContains(t, server.New().Serve(context.Background(), l), "no backend")
	_, err = l.Accept()
	require.ErrorIs(t, err, net.ErrClosed)
}

// Serve returns at once on a closed server and closes the listener.
func TestServerServeAfterClose(t *testing.T) {
	s := server.New(server.WithBackend(new(backend)))
	require.NoError(t, s.Close())

	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	require.NoError(t, s.Serve(context.Background(), l))
	_, err = l.Accept()
	require.ErrorIs(t, err, net.ErrClosed)
}

// Connections accepted while Close runs are closed as well: none is served
// after Close returned (it would stay open until the command timeout).
func TestServerCloseWhileAccepting(t *testing.T) {
	for range 20 {
		s := server.New(server.WithBackend(new(backend)), server.WithLogger(slog.New(slog.DiscardHandler)),
			server.WithCommandTimeout(time.Minute))
		l, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		go func() { _ = s.Serve(context.Background(), l) }()

		var wg sync.WaitGroup
		for range 10 {
			wg.Go(func() {
				c, err := net.Dial("tcp", l.Addr().String())
				if err != nil {
					return // the listener is closed already
				}
				defer func() { _ = c.Close() }()
				_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
				_, err = io.Copy(io.Discard, c)
				assert.NotErrorIs(t, err, os.ErrDeadlineExceeded, "connection served after Close")
			})
		}
		time.Sleep(time.Millisecond)
		require.NoError(t, s.Close())
		wg.Wait()
	}
}

// RSET, QUIT and STARTTLS have no parameters (RFC 5321 section 4.1.1, RFC 3207
// section 4), the session goes on after the rejection.
func TestServerNoParameters(t *testing.T) {
	_, _, c, scanner, _ := testServerEhlo(t, nil, server.WithTLSConfig(tlsConfig(t)))

	for _, cmd := range []string{"RSET x", "QUIT now", "STARTTLS x", "starttls  x"} {
		expect(t, c, scanner, cmd, "501 5.5.4 ")
	}
	expect(t, c, scanner, "RSET", "250 ")
	expect(t, c, scanner, "STARTTLSX", "500 ")
	expect(t, c, scanner, "QUIT", "221 ")
}
