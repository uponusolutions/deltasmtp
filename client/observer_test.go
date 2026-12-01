package client

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"testing"
	"time"
	"unsafe"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/uponusolutions/deltasmtp/server"
	"github.com/uponusolutions/deltasmtp/tester/testserver"
)

type observerKey struct{}

// observer records the calls of an Observer.
type observer struct{ events []string }

func (o *observer) DialStart(ctx context.Context, addr string, implicitTLS bool) context.Context {
	o.events = append(o.events, fmt.Sprintf("DialStart %t %t", addr != "", implicitTLS))
	return context.WithValue(ctx, observerKey{}, "dial")
}

func (o *observer) DialEnd(ctx context.Context, c *Client, err error) {
	o.events = append(o.events, fmt.Sprintf("DialEnd %v %t %t", ctx.Value(observerKey{}), c.Connected(), err != nil))
}

func (o *observer) Closed(c *Client, connected time.Duration) {
	o.events = append(o.events, fmt.Sprintf("Closed %t %t", c.Connected(), connected > 0))
}

// A failed dial ends with its error, the context of DialStart is passed on.
func TestObserverDialError(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := l.Addr().String()
	require.NoError(t, l.Close()) // nothing listens

	o := &observer{}
	c := New(WithObserver(o))
	require.Error(t, c.Dial(t.Context(), addr))
	require.Error(t, c.DialTLS(t.Context(), nil, addr))
	assert.Equal(t, []string{
		"DialStart true false", "DialEnd dial false true",
		"DialStart true true", "DialEnd dial false true",
	}, o.events)
}

// observedServer starts a test server and returns its address.
func observedServer(t *testing.T) string {
	t.Helper()
	s := testserver.Standard(server.WithLogger(slog.New(slog.DiscardHandler)))
	l, err := s.Listen()
	require.NoError(t, err)
	go func() { _ = s.Serve(context.Background(), l) }()
	t.Cleanup(func() { _ = s.Close() })
	return l.Addr().String()
}

// Every connection set up is reported closed once: by Quit, by Dial for the
// next one and by Close, a second Close reports nothing.
func TestObserverClosed(t *testing.T) {
	addr := observedServer(t)
	o := &observer{}
	c := New(WithObserver(o))

	require.NoError(t, c.Dial(t.Context(), addr))
	require.NoError(t, c.Quit())
	require.True(t, c.PipeliningActive())
	require.NoError(t, c.QuitResponse())
	require.NoError(t, c.Dial(t.Context(), addr))
	require.NoError(t, c.Dial(t.Context(), addr)) // closes the previous one
	require.NoError(t, c.Close())
	require.NoError(t, c.Close())
	assert.Equal(t, []string{
		"DialStart true false", "DialEnd dial true false", "Closed false true",
		"DialStart true false", "DialEnd dial true false",
		"DialStart true false", "Closed false true", "DialEnd dial true false", // Dial closes first
		"Closed false true",
	}, o.events)
}

// An unobserved client has no connection time to report.
func TestClosedUnobserved(t *testing.T) {
	addr := observedServer(t)
	c := New()
	require.NoError(t, c.Dial(t.Context(), addr))
	assert.Zero(t, c.session.connected)
	require.NoError(t, c.Close())
}

// NopObserver implements every method, embedded it fills in those not overridden.
func TestNopObserver(t *testing.T) {
	type partial struct{ NopObserver }
	addr := observedServer(t)
	c := New(WithObserver(partial{}))
	require.NoError(t, c.Dial(t.Context(), addr))
	require.NoError(t, c.Quit())
	assert.Equal(t, t.Context(), NopObserver{}.DialStart(t.Context(), addr, false))
}

func TestWithObserverNil(t *testing.T) {
	cfg := DefaultConfig()
	WithObserver(&observer{})(&cfg)
	require.NotNil(t, cfg.observer)
	WithObserver(nil)(&cfg)
	assert.Nil(t, cfg.observer)
}

// Client stays in the size class of 448 bytes: session.connected takes the
// word pipeliningState.pending freed as int32.
func TestClientSize(t *testing.T) {
	assert.Equal(t, uintptr(448), unsafe.Sizeof(Client{}))
}
