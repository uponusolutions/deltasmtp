package server

import (
	"context"
	"crypto/tls"
	"io"
	"log/slog"

	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/go-sasl"
)

// Backend is a SMTP server backend.
type Backend interface {
	NewSession(ctx context.Context, c *Conn) (context.Context, Session, error)
}

// BackendFunc is an adapter to allow the use of an ordinary function as a
// Backend.
type BackendFunc func(ctx context.Context, c *Conn) (context.Context, Session, error)

// NewSession calls f(c).
// The returning context is used in the session.
func (f BackendFunc) NewSession(ctx context.Context, c *Conn) (context.Context, Session, error) {
	return f(ctx, c)
}

// Session is used by servers to respond to an SMTP client.
//
// The methods are called when the remote client issues the matching command.
type Session interface {
	// Discard currently processed message.
	// Called on RSET, on a repeated EHLO or HELO, after every message (accepted or
	// rejected) and after a TLS upgrade, which is when upgrade is true.
	// The returning context replaces the context used in the rest of the session, a nil
	// context keeps the current one. ctx is the context of the session: it is canceled
	// when the connection ends and carries the values set by NewSession. To attach values
	// per message derive from the context returned by NewSession, not from ctx, or the
	// contexts of all messages chain up. Never return an unrelated context such as
	// context.Background(), the session would lose cancellation and values.
	// The next call gets the context returned here, so the session has to keep the
	// context of NewSession itself:
	//
	//	func (b *backend) NewSession(ctx context.Context, _ *server.Conn) (context.Context, server.Session, error) {
	//		return ctx, &session{base: ctx}, nil
	//	}
	//
	//	func (s *session) Reset(context.Context, bool) (context.Context, error) {
	//		return context.WithValue(s.base, messageIDKey, newID()), nil
	//	}
	Reset(ctx context.Context, upgrade bool) (context.Context, error)

	// Free all resources associated with session.
	// Error is set if an error occurred during session or connection.
	// Close is always called after the session is done.
	Close(ctx context.Context, err error)

	// Returns logger to use when an error occurs inside a session.
	// If no logger is returned the default *slog.Logger is used.
	Logger(ctx context.Context) *slog.Logger

	// Set return path for currently processed message.
	// A *deltasmtp.StatusError with a negative reply rejects MAIL with that reply,
	// any other error is logged and rejects it with 451 4.0.0.
	Mail(ctx context.Context, from string, opts *deltasmtp.MailOptions) error

	// Add recipient for currently processed message.
	// A *deltasmtp.StatusError with a negative reply rejects RCPT with that reply,
	// any other error is logged and rejects it with 451 4.0.0.
	Rcpt(ctx context.Context, to string, opts *deltasmtp.RcptOptions) error

	// Verify checks the validity of an email address on the server.
	// A returned status is sent as the positive reply, e.g. 250 (address exists), 251
	// (forwarded) or 252 (accepted, not verified), nil sends 252 2.5.0. To reject the
	// address return a *deltasmtp.StatusError with a negative reply as error, it is sent
	// as reply. Any other error closes the connection. A negative status returned
	// without an error is sent as it is too, but it is not the intended way to reject.
	Verify(ctx context.Context, addr string, opts *deltasmtp.VrfyOptions) (*deltasmtp.Status, error)

	// Set currently processed message contents and send it.
	// For DATA, the first call of r sends the 354 reply to the client, which then
	// sends the message. Return a *deltasmtp.StatusError without calling r to reject
	// DATA before the message is sent (RFC 5321 section 4.1.1.4), e.g. if the client
	// isn't authenticated. If r is called then the data must be consumed completely
	// before returning, and the reader is only valid until Data returns.
	// The queueid is sent to the client in the reply, it need not be unique.
	// A *deltasmtp.StatusError with a negative reply rejects the message with that
	// reply, any other error closes the connection. With BDAT the reader returns
	// deltasmtp.ErrBDATReset or deltasmtp.ErrBDATQuit if the client sends RSET or
	// QUIT instead of the next chunk, the session should return it.
	Data(ctx context.Context, r func() io.Reader) (queueid string, err error)

	// AuthMechanisms returns valid auth mechanism.
	// Nil or an empty list means no authentication mechanism is allowed.
	AuthMechanisms(ctx context.Context) []string

	// Auth returns a matching sasl server for the given mech.
	Auth(ctx context.Context, mech string) (sasl.Server, error)

	// STARTTLS returns a valid *tls.Config.
	// Is called with the default tls config and the returned tls config is used in the tls upgrade.
	// If the tls.Config is nil or an error is returned, the tls upgrade is aborted and the connection closed.
	// The *tls.Config received must not be changed.
	STARTTLS(ctx context.Context, tls *tls.Config) (*tls.Config, error)
}
