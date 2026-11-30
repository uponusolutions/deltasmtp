package server

import (
	"context"
	"crypto/tls"
	"log/slog"

	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/go-sasl"
)

// BaseSession implements the methods of Session which most backends don't need,
// embed it and implement the rest, at least Data:
//
//	type mySession struct{ server.BaseSession }
//
//	func (s *mySession) Data(ctx context.Context, r func() io.Reader) (string, error) { ... }
//
// It has no Data on purpose, so a session which forgets it doesn't compile instead of
// silently dropping every message.
//
// Its methods accept everything and offer nothing: MAIL, RCPT and VRFY succeed (VRFY
// replies 252), no authentication mechanism is offered, STARTTLS keeps the TLS config of
// the server and Reset keeps the context. Override a method to change that.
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

// Logger returns nil, the default logger is used.
func (BaseSession) Logger(context.Context) *slog.Logger { return nil }

// Mail accepts every sender.
func (BaseSession) Mail(context.Context, string, *deltasmtp.MailOptions) error { return nil }

// Rcpt accepts every recipient.
func (BaseSession) Rcpt(context.Context, string, *deltasmtp.RcptOptions) error { return nil }

// Verify replies 252, the address is accepted but not verified.
func (BaseSession) Verify(context.Context, string, *deltasmtp.VrfyOptions) (*deltasmtp.Status, error) {
	return nil, nil
}

// AuthMechanisms offers no authentication mechanism.
func (BaseSession) AuthMechanisms(context.Context) []string { return nil }

// Auth rejects every mechanism, none is offered.
func (BaseSession) Auth(context.Context, string) (sasl.Server, error) {
	return nil, deltasmtp.ErrAuthUnsupported
}

// STARTTLS keeps the TLS config of the server.
func (BaseSession) STARTTLS(_ context.Context, cfg *tls.Config) (*tls.Config, error) {
	return cfg, nil
}
