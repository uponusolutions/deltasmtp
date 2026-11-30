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
	// NewSession is called for every new connection, with implicit TLS after
	// the handshake. The returned context is used for the session. An error
	// closes the connection: a *deltasmtp.StatusError with a negative reply is
	// sent instead of the greeting (e.g. 554 for a blocked client, RFC 5321
	// section 3.1), any other error is answered with 421 4.4.0.
	NewSession(ctx context.Context, c *Conn) (context.Context, Session, error)
}

// BackendFunc is an adapter to allow the use of an ordinary function as a
// Backend.
type BackendFunc func(ctx context.Context, c *Conn) (context.Context, Session, error)

// NewSession calls f(ctx, c).
func (f BackendFunc) NewSession(ctx context.Context, c *Conn) (context.Context, Session, error) {
	return f(ctx, c)
}

// Session is used by servers to respond to an SMTP client.
//
// The methods are called when the remote client issues the matching command.
// A session may implement LoggerSession, VerifySession, AuthSession and
// STARTTLSSession as well, otherwise the server uses their defaults.
type Session interface {
	// Discard currently processed message.
	// Called on RSET, on a repeated EHLO or HELO, after every message (accepted or
	// rejected) and on the EHLO after a TLS upgrade, which is when upgrade is true.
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
	//
	// A *deltasmtp.StatusError with a negative reply is sent instead of the reply
	// to the command (e.g. RSET or the end of a message), any other error closes
	// the connection.
	Reset(ctx context.Context, upgrade bool) (context.Context, error)

	// Free all resources associated with session.
	// Error is set if an error occurred during session or connection.
	// Close is always called after the session is done.
	Close(ctx context.Context, err error)

	// Set return path for currently processed message.
	// A *deltasmtp.StatusError with a negative reply rejects MAIL with that reply,
	// any other error is logged and rejects it with 451 4.0.0.
	Mail(ctx context.Context, from string, opts *deltasmtp.MailOptions) error

	// Add recipient for currently processed message. to may be "Postmaster"
	// without domain, which every server must accept for its postmaster
	// (RFC 5321 section 4.1.1.3), any case is passed as "Postmaster".
	// A *deltasmtp.StatusError with a negative reply rejects RCPT with that reply,
	// any other error is logged and rejects it with 451 4.0.0.
	Rcpt(ctx context.Context, to string, opts *deltasmtp.RcptOptions) error

	// Set currently processed message contents and send it.
	// r returns the message, the server discards what isn't read (e.g. after a
	// rejection), so reading it to the end isn't required. The reader is only
	// valid until Data returns.
	// With DATA the first call of r sends the 354 reply, the client sends the
	// message only after it. Return a *deltasmtp.StatusError without calling r
	// to reject DATA before the message is sent (RFC 5321 section 4.1.1.4), e.g.
	// if the client isn't authenticated. A nil error without calling r is
	// answered with 451 4.3.0 (deltasmtp.ErrDataNotRead).
	// The queueid is sent to the client in the reply, it doesn't need to be unique.
	// A *deltasmtp.StatusError with a negative reply rejects the message with that
	// reply, any other error closes the connection. With BDAT the reader returns
	// deltasmtp.ErrBDATReset or deltasmtp.ErrBDATQuit if the client sends RSET or
	// QUIT instead of the next chunk, the session should return it.
	Data(ctx context.Context, r func() io.Reader) (queueid string, err error)
}

// LoggerSession is a Session with its own logger.
// Without it, or if Logger returns nil, the logger of the server is used.
type LoggerSession interface {
	Logger(ctx context.Context) *slog.Logger
}

// VerifySession is a Session answering VRFY.
// Without it, every VRFY is answered with 252 2.5.0 (deltasmtp.VRFY).
type VerifySession interface {
	// Verify checks the validity of an email address on the server.
	// A returned status is sent as the positive reply, e.g. 250 (address exists),
	// 251 (forwarded) or 252 (accepted, not verified), nil sends 252 2.5.0. To
	// reject the address return a *deltasmtp.StatusError with a negative reply as
	// error, it is sent as reply. A negative status returned without an error is
	// a rejection as well. Any other error closes the connection.
	Verify(ctx context.Context, addr string, opts *deltasmtp.VrfyOptions) (*deltasmtp.Status, error)
}

// AuthSession is a Session supporting AUTH (RFC 4954).
// Without it, no authentication mechanism is offered.
type AuthSession interface {
	// AuthMechanisms returns the auth mechanisms offered in the EHLO reply.
	// Nil or an empty list means no authentication mechanism is allowed.
	AuthMechanisms(ctx context.Context) []string

	// Auth returns the SASL server for mech, one of AuthMechanisms. An error of
	// Auth or of the SASL server rejects AUTH: a negative *deltasmtp.StatusError
	// with that reply (e.g. deltasmtp.ErrAuthFailed for wrong credentials), any
	// other error with 454 4.7.0 (temporary failure). A nil sasl.Server without
	// an error is answered with 451 4.0.0 (deltasmtp.ErrNoAuthHandler).
	Auth(ctx context.Context, mech string) (sasl.Server, error)
}

// STARTTLSSession is a Session choosing the TLS config of STARTTLS.
// Without it, the TLS config of the server is used.
type STARTTLSSession interface {
	// STARTTLS returns a valid *tls.Config.
	// Is called with the default tls config and the returned tls config is used in the tls upgrade.
	// An error rejects STARTTLS and the session goes on without TLS: a negative
	// *deltasmtp.StatusError with that reply, any other error, like a nil
	// tls.Config, with 451.
	// The *tls.Config received must not be changed.
	STARTTLS(ctx context.Context, tls *tls.Config) (*tls.Config, error)
}
