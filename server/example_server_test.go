package server_test

import (
	"context"
	"io"
	"log"
	"time"

	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/deltasmtp/server"
	"github.com/uponusolutions/go-sasl"
)

// The Backend implements SMTP server methods.
type Backend struct{}

// NewSession is called once per connection, before the server's greeting.
func (*Backend) NewSession(ctx context.Context, c *server.Conn) (context.Context, server.Session, error) {
	return ctx, &Session{conn: c}, nil
}

// A Session holds the state of one connection. BaseSession provides Reset and
// Close, which this example doesn't need.
type Session struct {
	server.BaseSession
	conn *server.Conn
}

// AuthMechanisms returns a slice of available auth mechanisms; only PLAIN is
// supported in this example.
func (*Session) AuthMechanisms(_ context.Context) []string {
	return []string{sasl.Plain}
}

// Auth is the handler for supported authenticators.
func (*Session) Auth(_ context.Context, _ string) (sasl.Server, error) {
	return sasl.NewPlainServer(func(_, username, password string) error {
		if username != "username" || password != "password" {
			return deltasmtp.ErrAuthFailed // 535, a plain error would be a temporary 454
		}
		return nil
	}), nil
}

func (s *Session) Mail(_ context.Context, from string, _ *deltasmtp.MailOptions) error {
	if !s.conn.Authenticated() {
		return deltasmtp.ErrAuthRequired
	}
	log.Println("Mail from:", from)
	return nil
}

func (s *Session) Rcpt(_ context.Context, to string, _ *deltasmtp.RcptOptions) error {
	if !s.conn.Authenticated() {
		return deltasmtp.ErrAuthRequired
	}
	log.Println("Rcpt to:", to)
	return nil
}

func (s *Session) Data(_ context.Context, env *server.Envelope, r func() io.Reader) (string, error) {
	if !s.conn.Authenticated() {
		return "", deltasmtp.ErrAuthRequired
	}

	b, err := io.ReadAll(r())
	if err != nil {
		return "", err
	}
	log.Println("Data from", env.From, "to", len(env.Rcpts), "recipients:", string(b))
	return "", nil
}

// ExampleServer runs an example SMTP server.
//
// It can be tested manually with e.g. netcat:
//
//	> netcat -C localhost 1025
//	EHLO localhost
//	AUTH PLAIN
//	AHVzZXJuYW1lAHBhc3N3b3Jk
//	MAIL FROM:<root@nsa.gov>
//	RCPT TO:<root@gchq.gov.uk>
//	DATA
//	Hey <3
//	.
func ExampleServer() {
	be := &Backend{}
	addr := "localhost:1025"

	s := server.New(
		server.WithBackend(be),
		server.WithAddr(addr),
		server.WithHostname("localhost"),
		server.WithCommandTimeout(10*time.Second),
		server.WithMaxMessageBytes(1024*1024),
		server.WithMaxRecipients(50),
	)

	log.Println("Starting server at", addr)
	if err := s.ListenAndServe(context.Background()); err != nil {
		log.Fatal(err)
	}
}
