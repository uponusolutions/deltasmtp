package client

import (
	"context"
	"time"
)

// Observer observes the connections of a client, e.g. for tracing and metrics
// (module github.com/uponusolutions/deltasmtp/otelsmtp implements it with
// OpenTelemetry). See WithObserver.
//
// The methods are called on the goroutine using the client. They must not keep
// c beyond the call, nor call methods of c that send commands or close the
// connection.
//
// Methods may be added to Observer: embed NopObserver in an implementation, it
// keeps compiling and ignores the new ones.
type Observer interface {
	// DialStart is called when Dial or DialTLS starts connecting to addr. The
	// returned context is used for the connection setup (dial, TLS handshake,
	// greeting and EHLO) and passed to DialEnd.
	DialStart(ctx context.Context, addr string, implicitTLS bool) context.Context
	// DialEnd is called once the connection of DialStart is set up, err nil if it
	// succeeded (c is connected), otherwise the error Dial returns.
	DialEnd(ctx context.Context, c *Client, err error)
	// Closed is called once a connection DialEnd reported as set up is closed:
	// by Close, Quit or a method closing it after a failure, also by Dial (or
	// DialTLS) closing it for a new one. connected is the time since DialEnd.
	// A connection closed by the context of CloseOnDone is reported once the
	// client closes it as well, e.g. on the next command or Close.
	Closed(c *Client, connected time.Duration)
}

// NopObserver is an Observer that observes nothing. Embed it in an
// implementation of Observer: it implements the methods not overridden, also
// those added to Observer later.
type NopObserver struct{}

var _ Observer = NopObserver{}

// DialStart returns ctx.
func (NopObserver) DialStart(ctx context.Context, _ string, _ bool) context.Context { return ctx }

// DialEnd does nothing.
func (NopObserver) DialEnd(context.Context, *Client, error) {}

// Closed does nothing.
func (NopObserver) Closed(*Client, time.Duration) {}

// WithObserver sets the observer of the connections, see Observer.
// Defaults to nil: nothing is observed, without any cost.
func WithObserver(observer Observer) Option {
	return func(c *Config) {
		if observer == nil {
			c.observer = nil
		} else {
			c.observer = &observer
		}
	}
}
