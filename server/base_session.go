package server

import (
	"context"

	"github.com/uponusolutions/deltasmtp"
)

// BaseSession implements the methods of Session which most backends don't need,
// embed it and implement the rest, at least Data:
//
//	type mySession struct{ server.BaseSession }
//
//	func (s *mySession) Data(ctx context.Context, env *server.Envelope, r func() io.Reader) (string, error) { ... }
//
// It has no Data on purpose, so a session which forgets it doesn't compile instead of
// silently dropping every message.
//
// Its methods accept everything: MAIL and RCPT succeed and Reset keeps the context.
// Override a method to change that. The optional interfaces (LoggerSession,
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

// Rcpt accepts every recipient.
func (BaseSession) Rcpt(context.Context, string, *deltasmtp.RcptOptions) error { return nil }
