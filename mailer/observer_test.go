package mailer

import (
	"context"
	"crypto/tls"
	"fmt"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/uponusolutions/deltasmtp/client"
	"github.com/uponusolutions/deltasmtp/server"
	"github.com/uponusolutions/deltasmtp/tester/testserver"
)

type observerKey struct{}

// observer records the calls of a mailer.Observer and client.Observer.
type observer struct {
	events []string
}

func (o *observer) SendStart(ctx context.Context, _ *Mailer, from string, rcpts []string) context.Context {
	o.events = append(o.events, fmt.Sprintf("SendStart %v %s %d", ctx.Value(observerKey{}), from, len(rcpts)))
	return context.WithValue(ctx, observerKey{}, "send")
}

func (o *observer) SendEnd(ctx context.Context, m *Mailer, res Report, err error) {
	o.events = append(o.events, fmt.Sprintf("SendEnd %v %t %d %d %v",
		ctx.Value(observerKey{}), m.Connected(), len(res.Responses), len(res.Failures), err))
}

func (o *observer) Connected(ctx context.Context, m *Mailer, fallback error) {
	_, isTLS := m.Client().TLSConnectionState()
	o.events = append(o.events, fmt.Sprintf("Connected %v %t %v", ctx.Value(observerKey{}), isTLS, fallback))
}

func (o *observer) Transferred(ctx context.Context, _ *Mailer, size int64, transfer, reply time.Duration, err error) {
	o.events = append(o.events, fmt.Sprintf("Transferred %v %d %t %t %v",
		ctx.Value(observerKey{}), size, transfer > 0, reply > 0, err))
}

func (o *observer) DialStart(ctx context.Context, addr string, implicitTLS bool) context.Context {
	o.events = append(o.events, fmt.Sprintf("DialStart %v %t %t", ctx.Value(observerKey{}), addr != "", implicitTLS))
	return context.WithValue(ctx, observerKey{}, "dial")
}

func (o *observer) DialEnd(ctx context.Context, c *client.Client, err error) {
	o.events = append(o.events, fmt.Sprintf("DialEnd %v %t %v", ctx.Value(observerKey{}), c.Connected(), err))
}

func (o *observer) Closed(c *client.Client, connected time.Duration) {
	o.events = append(o.events, fmt.Sprintf("Closed %t %t", c.Connected(), connected > 0))
}

func TestObserver(t *testing.T) {
	o := &observer{}
	ctx := context.WithValue(t.Context(), observerKey{}, "caller")
	m := New(withTestServer(addr[0]), WithObserver(o))
	defer func() { _ = m.Disconnect() }()

	res, err := m.Send(ctx, "alice@example.com", []string{"bob@example.com", "notfound@example.com"}, "Hi\r\n")
	require.NoError(t, err)
	require.Len(t, res.Failures, 1)

	// The context of SendStart is used for the connection, the dial is
	// observed as well: o is a client.Observer.
	assert.Equal(t, []string{
		"SendStart caller alice@example.com 2",
		"DialStart send true false",
		"DialEnd dial true <nil>",
		"Connected send true <nil>", // STARTTLS
		"Transferred send 4 true true <nil>",
		"SendEnd send true 1 1 <nil>",
	}, o.events)
}

func TestObserverSendError(t *testing.T) {
	o := &observer{}
	_, err := New(WithObserver(o)).Send(t.Context(), "alice@example.com", []string{"bob@example.com"}, "Hi\r\n")
	require.ErrorIs(t, err, ErrNoServerAddress)
	assert.Equal(t, []string{
		"SendStart <nil> alice@example.com 1",
		"SendEnd send false 0 1 smtp: no server address",
	}, o.events)
}

// sendObserver is only a mailer.Observer, the client isn't observed.
type sendObserver struct{}

func (sendObserver) SendStart(ctx context.Context, _ *Mailer, _ string, _ []string) context.Context {
	return ctx
}

func (sendObserver) SendEnd(context.Context, *Mailer, Report, error) {}

func (sendObserver) Connected(context.Context, *Mailer, error) {}

func (sendObserver) Transferred(context.Context, *Mailer, int64, time.Duration, time.Duration, error) {
}

func TestObserverWithoutClient(t *testing.T) {
	cfg := NewConfig(WithObserver(sendObserver{}))
	require.NotNil(t, cfg.extra.observer)
	assert.Equal(t, Observer(sendObserver{}), *cfg.extra.observer)
	assert.Equal(t, client.DefaultConfig(), cfg.client, "the client config is unchanged")
}

func TestWithMaxTransactionsClamped(t *testing.T) {
	assert.Equal(t, int32(math.MaxInt32), NewConfig(WithMaxTransactions(math.MaxInt)).extra.maxTransactions)
	assert.Equal(t, int32(0), NewConfig(WithMaxTransactions(math.MinInt)).extra.maxTransactions)
	assert.Nil(t, NewConfig(WithObserver(nil)).extra.observer)
}

// SecurityPreferStartTLS reports why it goes on without TLS.
func TestObserverFallback(t *testing.T) {
	plain := testserver.Standard(serverBase, server.WithTLSConfig(nil)) // doesn't offer STARTTLS
	l, err := plain.Listen()
	require.NoError(t, err)
	go func() { _ = plain.Serve(context.Background(), l) }()
	t.Cleanup(func() { _ = plain.Close() })

	for _, tc := range []struct {
		name, server, connected string
		tls                     *tls.Config
	}{
		{"STARTTLS", addr[0], "Connected <nil> true <nil>", &tls.Config{ServerName: "localhost", RootCAs: testRoots}},
		{"NoSTARTTLS", l.Addr().String(), "Connected <nil> false " + ErrNoSTARTTLS.Error(), nil},
		// Without the test roots the handshake fails, the connection is dialed again.
		{"HandshakeFailed", addr[0], "Connected <nil> false tls: failed to verify certificate: " +
			"x509: certificate signed by unknown authority", &tls.Config{ServerName: "localhost"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := &observer{}
			m := New(WithServerAddresses(tc.server), WithTLSConfig(tc.tls),
				WithSecurity(SecurityPreferStartTLS), WithObserver(o))
			defer func() { _ = m.Disconnect() }()
			require.NoError(t, m.Connect(t.Context()))
			require.NotEmpty(t, o.events)
			assert.Equal(t, tc.connected, o.events[len(o.events)-1])
			// The connection that failed STARTTLS is closed before the plain one.
			closed := slices.Index(o.events, "Closed false true") >= 0
			assert.Equal(t, tc.name == "HandshakeFailed", closed, o.events)
			require.NoError(t, m.Disconnect())
			assert.Equal(t, "Closed false true", o.events[len(o.events)-1])
		})
	}
}
