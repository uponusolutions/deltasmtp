package server

import (
	"context"

	"github.com/uponusolutions/deltasmtp"
)

// BaseSession implements the methods of Session which most backends don't need,
// embed it and implement the rest, at least Rcpt and Data:
//
//	type mySession struct{ server.BaseSession }
//
//	func (s *mySession) Rcpt(ctx context.Context, to string, opts *deltasmtp.RcptOptions) error { ... }
//	func (s *mySession) Data(ctx context.Context, env *server.Envelope, r func() io.Reader) (string, error) { ... }
//
// Rcpt and Data decide what the server accepts, so they have no default on purpose: a
// session which forgets one doesn't compile, instead of accepting every recipient or
// silently dropping every message.
//
// Its methods do nothing: Mail accepts every sender, Reset keeps the context and Close
// does nothing. Override a method to change that. The optional interfaces (LoggerSession,
// VerifySession, AuthSession and STARTTLSSession) are not implemented, so the
// server uses their defaults unless the session implements them itself.
//
// To attach values per message, override Reset and derive from the context of NewSession,
// see Session.Reset.
type BaseSession struct{}

// Reset keeps the context.
func (BaseSession) Reset(ctx context.Context, _ bool) (context.Context, error) {
	return ctx, nil
}

// Close does nothing.
func (BaseSession) Close(context.Context, error) {}

// Mail accepts every sender.
func (BaseSession) Mail(context.Context, string, *deltasmtp.MailOptions) error { return nil }
