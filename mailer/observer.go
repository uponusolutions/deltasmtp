package mailer

import (
	"context"
	"time"

	"github.com/uponusolutions/deltasmtp/client"
)

// Observer observes the mails sent by a Mailer, e.g. for tracing and metrics
// (module github.com/uponusolutions/deltasmtp/otelsmtp implements it with
// OpenTelemetry). See WithObserver.
//
// The methods are called on the goroutine using the mailer. They must not keep
// m, rcpts or res beyond the call, nor call methods of m that send commands.
//
// Methods may be added to Observer: embed NopObserver in an implementation, it
// keeps compiling and ignores the new ones. The connections, including when
// they close, are observed by a client.Observer (see WithObserver).
type Observer interface {
	// SendStart is called when Mailer.Send or Mailer.SendAdvanced starts sending
	// a mail from from to rcpts, also for every server of the package function
	// Send. The returned context is used for sending, e.g. connecting, and passed
	// to SendEnd.
	SendStart(ctx context.Context, m *Mailer, from string, rcpts []string) context.Context
	// SendEnd is called once the mail of SendStart is sent, with the result of
	// Mailer.SendAdvanced.
	SendEnd(ctx context.Context, m *Mailer, res Report, err error)

	// Connected is called once m connected to a server, secured and
	// authenticated as configured (see WithSecurity), with the context of
	// SendStart, Mailer.Connect or Verifier.Verify. Whether the connection is encrypted tells
	// m.Client().TLSConnectionState. fallback is why SecurityPreferStartTLS goes
	// on without TLS: ErrNoSTARTTLS if the server doesn't offer STARTTLS,
	// otherwise the error of STARTTLS (e.g. a failed handshake, the connection
	// was dialed again). It is nil for a connection secured as configured.
	Connected(ctx context.Context, m *Mailer, fallback error)

	// Transferred is called after the content of a message was written in a
	// transaction, with the context of SendStart. size is the bytes written,
	// transfer the time writing them, reply the time from then until the reply
	// to the message: the rest of the transfer (the buffered data, up to the
	// write buffer of the client and the socket buffer of the system) and the
	// processing of the server. size divided by transfer plus reply is the
	// rate the message was sent with, at least. err is the error of writing or
	// of the reply (e.g. a rejection), nil if the message was accepted.
	Transferred(ctx context.Context, m *Mailer, size int64, transfer, reply time.Duration, err error)
}

// NopObserver is an Observer that observes nothing. Embed it in an
// implementation of Observer: it implements the methods not overridden, also
// those added to Observer later. It isn't a client.Observer: to observe the
// connections as well, embed client.NopObserver too, under an alias as the
// field names would collide:
//
//	type clientNop = client.NopObserver
//
//	type observer struct {
//		mailer.NopObserver
//		clientNop
//	}
type NopObserver struct{}

var _ Observer = NopObserver{}

// SendStart returns ctx.
func (NopObserver) SendStart(ctx context.Context, _ *Mailer, _ string, _ []string) context.Context {
	return ctx
}

// SendEnd does nothing.
func (NopObserver) SendEnd(context.Context, *Mailer, Report, error) {}

// Connected does nothing.
func (NopObserver) Connected(context.Context, *Mailer, error) {}

// Transferred does nothing.
func (NopObserver) Transferred(context.Context, *Mailer, int64, time.Duration, time.Duration, error) {
}

// WithObserver sets the observer of the mails sent, see Observer. If observer
// also implements client.Observer, it observes the connections as well (see
// client.WithObserver). Defaults to nil: nothing is observed, without any cost.
// A client observer stays set by a later WithObserver with an observer that
// isn't one (or nil), remove it with WithBasic(client.WithObserver(nil)).
func WithObserver(observer Observer) Option {
	return func(c *Config) {
		c.extra.observer = nil
		if observer != nil {
			c.extra.observer = &observer
		}
		if o, ok := observer.(client.Observer); ok {
			client.WithObserver(o)(&c.client)
		}
	}
}
