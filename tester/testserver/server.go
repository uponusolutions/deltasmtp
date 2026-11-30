// Package testserver implements a simple SMTP server for testing. All
// received mails are saved in a sync.Map with a key:
//
//	From+Recipient1+Recipient2
//
// Mails to the same sender and recipients will overwrite a previous
// received mail, when the recipients slice has the same order as
// in the mail received before.
package testserver

import (
	"context"
	"io"
	"sync"
	"time"

	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/deltasmtp/server"
	"github.com/uponusolutions/deltasmtp/tester"
)

// Standard returns a standard SMTP server listening on a random port of the
// loopback interface, it isn't reachable from the network.
func Standard(opts ...server.Option) *server.Server {
	defaultOpts := []server.Option{
		server.WithAddr("127.0.0.1:0"),
		server.WithCommandTimeout(10 * time.Second),
		server.WithMaxMessageBytes(1024 * 1024),
		server.WithMaxRecipients(100),
		server.WithBackend(NewBackend()),
	}

	return server.New(
		append(defaultOpts, opts...)...,
	)
}

///////////////////////////////////////////////////////////////////////////
// Backend
///////////////////////////////////////////////////////////////////////////

// Backend is the backend of the test server.
// It contains a sync.Map with all mails received.
type Backend struct {
	Mails sync.Map
	Mail  func(ctx context.Context, from string, options *deltasmtp.MailOptions) error
	Rcpt  func(ctx context.Context, to string, options *deltasmtp.RcptOptions) error
}

// NewBackend returns a new Backend with an empty (not nil) Mails map.
func NewBackend() *Backend {
	return &Backend{Mails: sync.Map{}}
}

// NewSession returns a new Session.
func (b *Backend) NewSession(ctx context.Context, _ *server.Conn) (context.Context, server.Session, error) {
	return ctx, newSession(b), nil
}

// GetBackend returns the concrete type *Backend from SMTP server.
func GetBackend(s *server.Server) *Backend {
	if s.Backend() == nil {
		return nil
	}

	b, ok := s.Backend().(*Backend)
	if !ok {
		return nil
	}

	return b
}

// Add adds mail to backends map.
func (b *Backend) Add(m *tester.Mail) {
	b.Mails.Store(m.LookupKey(), m)
}

// Load loads mail from 'from' to recipients 'recipients'. The ok
// result indicates whether value was found in the map.
func (b *Backend) Load(from string, recipients []string) (*tester.Mail, bool) {
	i, ok := b.Mails.Load(tester.LookupKey(from, recipients))
	if !ok {
		return nil, ok
	}

	m, ok := i.(*tester.Mail)
	return m, ok
}

///////////////////////////////////////////////////////////////////////////
// Session
///////////////////////////////////////////////////////////////////////////

// Session is a session of the test server, it stores every received mail in its Backend.
type Session struct {
	server.BaseSession
	backend *Backend
}

func newSession(b *Backend) *Session {
	return &Session{backend: b}
}

// Mail implements server.Session, it calls Backend.Mail if set.
func (s *Session) Mail(ctx context.Context, from string, options *deltasmtp.MailOptions) error {
	if s.backend.Mail != nil {
		return s.backend.Mail(ctx, from, options)
	}
	return nil
}

// Rcpt implements server.Session, it calls Backend.Rcpt if set.
func (s *Session) Rcpt(ctx context.Context, to string, options *deltasmtp.RcptOptions) error {
	if s.backend.Rcpt != nil {
		return s.backend.Rcpt(ctx, to, options)
	}
	return nil
}

// Data implements server.Session.
func (s *Session) Data(_ context.Context, env *server.Envelope, r func() io.Reader) (string, error) {
	data, err := io.ReadAll(r())
	if err != nil {
		return "", err
	}
	mail := &tester.Mail{From: env.From, Recipients: make([]string, len(env.Rcpts)), Data: data}
	for i, rcpt := range env.Rcpts {
		mail.Recipients[i] = rcpt.To
	}
	s.backend.Add(mail)
	return "", nil
}
