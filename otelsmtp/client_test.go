package otelsmtp_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/uponusolutions/deltasmtp/client"
	"github.com/uponusolutions/deltasmtp/mailer"
	"github.com/uponusolutions/deltasmtp/otelsmtp"
	"github.com/uponusolutions/deltasmtp/server"
	"github.com/uponusolutions/deltasmtp/tester"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

func TestTelemetryDialError(t *testing.T) {
	r := newRecorder(t)
	c := client.New(client.WithObserver(r.tel))
	require.Error(t, c.Dial(t.Context(), closedAddr(t)))

	dial := r.span(t, "smtp.dial")
	assert.Equal(t, codes.Error, dial.Status().Code)
	assert.Equal(t, "_OTHER", attr(dial.Attributes(), "error.type").AsString())

	// A failed dial is no connection: neither active nor closed.
	require.NoError(t, c.Close())
	assert.False(t, hasMetric(t, r, "smtp.client.active_connections"))
	assert.False(t, hasMetric(t, r, "smtp.client.connection.duration"))
}

// A connection of a client counts as active from the dial until it is closed.
func TestTelemetryClientConnection(t *testing.T) {
	r := newRecorder(t)
	srv, addr := startServer(t, r.tel)
	defer func() { _ = srv.Shutdown(t.Context()) }()
	c := client.New(client.WithObserver(r.tel))
	require.NoError(t, c.Dial(t.Context(), addr))

	active := metricData[metricdata.Sum[int64]](t, r, "smtp.client.active_connections")
	require.Len(t, active.DataPoints, 1)
	assert.Equal(t, int64(1), active.DataPoints[0].Value)

	require.NoError(t, c.Close())
	active = metricData[metricdata.Sum[int64]](t, r, "smtp.client.active_connections")
	assert.Equal(t, int64(0), active.DataPoints[0].Value)
	duration := metricData[metricdata.Histogram[float64]](t, r, "smtp.client.connection.duration")
	require.Len(t, duration.DataPoints, 1)
	assert.Equal(t, uint64(1), duration.DataPoints[0].Count)
}

// closedAddr returns an address nothing listens on.
func closedAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := l.Addr().String()
	require.NoError(t, l.Close())
	return addr
}

// An address without a port is server.address alone.
func TestTelemetryDialAddressWithoutPort(t *testing.T) {
	r := newRecorder(t)
	ctx := r.tel.DialStart(t.Context(), "mail.example.com", false)
	r.tel.DialEnd(ctx, client.New(), nil)
	dial := r.span(t, "smtp.dial")
	assert.Equal(t, "mail.example.com", attr(dial.Attributes(), "server.address").AsString())
	assert.False(t, attr(dial.Attributes(), "server.port").AsBool())
}

// A server that can't be reached fails the recipients temporarily, without a reply code.
func TestTelemetryConnectionFailure(t *testing.T) {
	r := newRecorder(t)
	report, err := mailer.Send(t.Context(), "alice@example.com", []string{"bob@example.com"}, eml,
		mailer.WithServerAddresses(closedAddr(t)), mailer.WithSecurity(mailer.SecurityPlain),
		mailer.WithObserver(r.tel))
	require.NoError(t, err)
	require.Len(t, report.Failures, 1)

	sum := metricData[metricdata.Sum[int64]](t, r, "smtp.client.recipients")
	require.Len(t, sum.DataPoints, 1)
	outcome, _ := sum.DataPoints[0].Attributes.Value(otelsmtp.RecipientOutcomeKey)
	assert.Equal(t, "temporary", outcome.AsString())
	_, hasCode := sum.DataPoints[0].Attributes.Value(otelsmtp.ReplyCodeKey)
	assert.False(t, hasCode)
	assert.Equal(t, codes.Error, r.span(t, "smtp.send").Status().Code)
}

// A mail no recipient was accepted for fails the span smtp.send, without an error of Send.
func TestTelemetryNoRecipientAccepted(t *testing.T) {
	r := newRecorder(t)
	_, addr := startServer(t, r.tel)
	report, err := mailer.Send(t.Context(), "alice@example.com", []string{"bad@example.com"}, eml,
		mailer.WithServerAddresses(addr), mailer.WithSecurity(mailer.SecurityPlain), mailer.WithObserver(r.tel))
	require.NoError(t, err)
	require.Len(t, report.Failures, 1)

	send := r.span(t, "smtp.send")
	assert.Equal(t, codes.Error, send.Status().Code)
	assert.Empty(t, attr(send.Attributes(), "error.type").AsString(), "no error, the recipient was rejected")
}

// The TLS outcome of a mailer connection, the fallback of SecurityPreferStartTLS.
func TestTelemetryTLSOutcome(t *testing.T) {
	cert, err := tester.GenX509KeyPair("localhost")
	require.NoError(t, err)
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	require.NoError(t, err)
	roots := x509.NewCertPool()
	roots.AddCert(leaf)
	serverTLS := server.WithTLSConfig(&tls.Config{Certificates: []tls.Certificate{cert}})

	for _, tc := range []struct {
		name, outcome string
		serverOpts    []server.Option
		clientTLS     *tls.Config
		fallback      bool
	}{
		{"TLS", "tls", []server.Option{serverTLS}, &tls.Config{ServerName: "localhost", RootCAs: roots}, false},
		{"NoSTARTTLS", "no_starttls", nil, nil, true},
		{"STARTTLSFailed", "starttls_failed", []server.Option{serverTLS}, &tls.Config{ServerName: "localhost"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRecorder(t)
			_, addr := startServer(t, nil, tc.serverOpts...)
			_, err := mailer.Send(t.Context(), "alice@example.com", []string{"bob@example.com"}, eml,
				mailer.WithServerAddresses(addr), mailer.WithSecurity(mailer.SecurityPreferStartTLS),
				mailer.WithTLSConfig(tc.clientTLS), mailer.WithObserver(r.tel))
			require.NoError(t, err)

			conns := metricData[metricdata.Sum[int64]](t, r, "smtp.client.connections")
			require.Len(t, conns.DataPoints, 1)
			outcome, _ := conns.DataPoints[0].Attributes.Value(otelsmtp.TLSOutcomeKey)
			assert.Equal(t, tc.outcome, outcome.AsString())

			send := r.span(t, "smtp.send")
			assert.Equal(t, tc.outcome, attr(send.Attributes(), otelsmtp.TLSOutcomeKey).AsString())
			assert.Equal(t, tc.fallback, hasEvent(send, "smtp.tls.fallback"))
			for _, e := range send.Events() {
				if e.Name != "smtp.tls.fallback" {
					continue
				}
				// Not an error without STARTTLS, no error text (a reply may contain addresses).
				assert.Equal(t, tc.outcome, attr(e.Attributes, otelsmtp.TLSOutcomeKey).AsString())
				assert.Equal(t, tc.outcome == "starttls_failed", attr(e.Attributes, "error.type").AsString() != "")
				assert.Empty(t, attr(e.Attributes, "exception.message").AsString())
			}
		})
	}
}

func hasEvent(s sdktrace.ReadOnlySpan, name string) bool {
	for _, e := range s.Events() {
		if e.Name == name {
			return true
		}
	}
	return false
}

// A connection outside of a send doesn't change the span of the application.
func TestTelemetryConnectedForeignSpan(t *testing.T) {
	r := newRecorder(t)
	_, addr := startServer(t, nil)
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(r.spans))
	ctx, app := tp.Tracer("app").Start(context.Background(), "app")
	m := mailer.New(mailer.WithServerAddresses(addr), mailer.WithSecurity(mailer.SecurityPlain),
		mailer.WithObserver(r.tel))
	require.NoError(t, m.Connect(ctx))
	require.NoError(t, m.Disconnect())
	app.End()

	assert.Empty(t, attr(r.span(t, "app").Attributes(), otelsmtp.TLSOutcomeKey).AsString())
}
