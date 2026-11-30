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
	backend *Backend
	mail    *tester.Mail
}

func newSession(b *Backend) *Session {
	return &Session{
		backend: b,
		mail:    &tester.Mail{},
	}
}

// Reset implements server.Session.
func (s *Session) Reset(ctx context.Context, _ bool) (context.Context, error) {
	s.mail = &tester.Mail{}

	return ctx, nil
}

// Close implements server.Session.
func (s *Session) Close(_ context.Context, _ error) {
	s.mail = &tester.Mail{}
}

// Mail implements server.Session, it calls Backend.Mail if set.
func (s *Session) Mail(ctx context.Context, from string, options *deltasmtp.MailOptions) error {
	if s.backend.Mail != nil {
		if err := s.backend.Mail(ctx, from, options); err != nil {
			return err
		}
	}

	s.mail.From = from

	return nil
}

// Rcpt implements server.Session, it calls Backend.Rcpt if set.
func (s *Session) Rcpt(ctx context.Context, to string, options *deltasmtp.RcptOptions) error {
	if s.backend.Rcpt != nil {
		if err := s.backend.Rcpt(ctx, to, options); err != nil {
			return err
		}
	}

	s.mail.Recipients = append(s.mail.Recipients, to)

	return nil
}

// Data implements server.Session.
func (s *Session) Data(_ context.Context, r func() io.Reader) (string, error) {
	var err error

	if s.mail.Data, err = io.ReadAll(r()); err != nil {
		return "", err
	}

	s.backend.Add(s.mail)

	return "", nil
}
