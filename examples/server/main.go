//go:build !cover

// Server runs a small receiving SMTP server: it accepts mail for one domain and
// for the postmaster, stores every message as a file (or logs a summary) and
// shuts down gracefully on Ctrl+C. With -cert and -key it offers STARTTLS.
//
//	go run ./examples/server -domain example.org -dir /tmp/mail
//
// Try it with a client like swaks (https://jetmore.org/john/code/swaks/):
//
//	swaks --server localhost:2525 --to bob@example.org
package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/deltasmtp/server"
)

func main() {
	addr := flag.String("addr", "localhost:2525", "address to listen on")
	hostname := flag.String("hostname", "localhost", "name in the greeting and EHLO reply")
	domain := flag.String("domain", "example.org", "domain to accept mail for")
	dir := flag.String("dir", "", "directory to store the messages in, empty only logs them")
	cert := flag.String("cert", "", "TLS certificate file for STARTTLS")
	key := flag.String("key", "", "TLS key file for STARTTLS")
	flag.Parse()

	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := run(logger, *addr, *hostname, *domain, *dir, *cert, *key); err != nil {
		logger.Error("server failed", slog.Any("err", err))
		os.Exit(1)
	}
}

func run(logger *slog.Logger, addr, hostname, domain, dir, cert, key string) error {
	opts := []server.Option{
		server.WithAddr(addr),
		server.WithHostname(hostname),
		server.WithLogger(logger),
		server.WithBackend(&backend{domain: domain, dir: dir, logger: logger}),
		// The defaults bound everything else, e.g. 20 errors and 100 recipients.
		server.WithMaxMessageBytes(25 << 20),
	}
	if cert != "" {
		pair, err := tls.LoadX509KeyPair(cert, key)
		if err != nil {
			return fmt.Errorf("load certificate: %w", err)
		}
		// STARTTLS is offered with a TLS config.
		opts = append(opts, server.WithTLSConfig(&tls.Config{Certificates: []tls.Certificate{pair}}))
	}
	s := server.New(opts...)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	served := make(chan error, 1)
	go func() { served <- s.ListenAndServe(context.Background()) }()
	logger.Info("listening", slog.String("addr", addr), slog.String("domain", domain))

	select {
	case err := <-served: // e.g. the address is in use
		return err
	case <-ctx.Done():
	}

	// Let running sessions finish, then close the rest.
	logger.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := s.Shutdown(shutdownCtx); err != nil {
		logger.Warn("closing remaining connections", slog.Any("err", err))
		_ = s.Close()
	}
	return nil
}

// backend creates a session per connection.
type backend struct {
	domain string
	dir    string
	logger *slog.Logger
	queued atomic.Uint64 // numbers the messages
}

func (b *backend) NewSession(ctx context.Context, c *server.Conn) (context.Context, server.Session, error) {
	b.logger.Info("connection", slog.String("remote", c.Conn().RemoteAddr().String()))
	return ctx, &session{backend: b}, nil
}

// session is the state of one connection: the envelope of the current mail.
type session struct {
	backend *backend
	from    string
	to      []string
}

func (s *session) Reset(ctx context.Context, _ bool) (context.Context, error) {
	s.from, s.to = "", nil
	return ctx, nil
}

func (s *session) Close(_ context.Context, err error) {
	if err != nil {
		s.backend.logger.Info("connection closed", slog.Any("err", err))
	}
}

func (s *session) Mail(_ context.Context, from string, _ *deltasmtp.MailOptions) error {
	s.from = from // "" is the null sender of bounces
	return nil
}

// errNoSuchUser rejects recipients of other domains, a permanent 550.
var errNoSuchUser = deltasmtp.NewStatus(550, deltasmtp.EnhancedCode{5, 1, 1}, "No such user here").Err()

func (s *session) Rcpt(_ context.Context, to string, _ *deltasmtp.RcptOptions) error {
	// Every server must accept mail for the postmaster (RFC 5321).
	_, domain, _ := strings.Cut(to, "@")
	if to != "Postmaster" && !strings.EqualFold(domain, s.backend.domain) {
		return errNoSuchUser
	}
	s.to = append(s.to, to)
	return nil
}

// errLocal rejects a message the server couldn't store, the client tries again.
var errLocal = deltasmtp.NewStatus(451, deltasmtp.EnhancedCode{4, 3, 0}, "Local error, try again later").Err()

func (s *session) Data(_ context.Context, r func() io.Reader) (string, error) {
	// WithMaxMessageBytes bounds the message, reading it into memory is safe.
	var msg bytes.Buffer
	if _, err := msg.ReadFrom(r()); err != nil {
		// e.g. too large, or RSET/QUIT instead of the next BDAT chunk: the
		// server needs the reader's error as it is.
		return "", err
	}

	id := fmt.Sprintf("%d-%d", time.Now().Unix(), s.backend.queued.Add(1))
	log := s.backend.logger.With(slog.String("id", id), slog.String("from", s.from),
		slog.Any("to", s.to), slog.Int("bytes", msg.Len()))

	if s.backend.dir != "" {
		if err := os.WriteFile(filepath.Join(s.backend.dir, id+".eml"), msg.Bytes(), 0o600); err != nil {
			log.Error("storing message", slog.Any("err", err))
			return "", errLocal
		}
	}
	log.Info("queued")
	return id, nil // the client sees "250 2.0.0 OK: queued as <id>"
}
