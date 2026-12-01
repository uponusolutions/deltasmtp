package otelsmtp_test

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/deltasmtp/client"
	"github.com/uponusolutions/deltasmtp/mailer"
	"github.com/uponusolutions/deltasmtp/otelsmtp"
	"github.com/uponusolutions/deltasmtp/server"
	"github.com/uponusolutions/deltasmtp/tester/testserver"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

// No address ends up in a span: neither from the failures of a send (their
// error lists the recipients) nor from a reply text quoting one.
func TestTelemetryNoAddresses(t *testing.T) {
	r := newRecorder(t)
	backend := testserver.NewBackend()
	backend.Rcpt = func(_ context.Context, to string, _ *deltasmtp.RcptOptions) error {
		if to == "bad@example.com" {
			return deltasmtp.NewStatus(550, deltasmtp.EnhancedCode{5, 1, 1}, "<bad@example.com>: no such user").Err()
		}
		return nil
	}
	srv := testserver.Standard(server.WithBackend(server.BackendFunc(
		func(ctx context.Context, c *server.Conn) (context.Context, server.Session, error) {
			_, s, err := backend.NewSession(ctx, c)
			return ctx, quotingSession{s}, err
		})), server.WithObserver(r.tel))
	l, err := srv.Listen()
	require.NoError(t, err)
	go func() { _ = srv.Serve(context.Background(), l) }()

	m := mailer.New(mailer.WithServerAddresses(l.Addr().String()), mailer.WithSecurity(mailer.SecurityPlain),
		mailer.WithObserver(r.tel))
	// No recipient accepted: the span fails without an error of Send.
	report, err := m.Send(t.Context(), "alice@example.com", []string{"bad@example.com"}, eml)
	require.NoError(t, err)
	require.Len(t, report.Failures, 1)
	// The message is rejected with a reply quoting the sender.
	_, err = m.Send(t.Context(), "alice@example.com", []string{"bob@example.com"}, eml)
	require.ErrorContains(t, err, "<alice@example.com> rejected")
	require.NoError(t, m.Disconnect())
	require.NoError(t, srv.Shutdown(t.Context()))

	descriptions := map[string]bool{}
	for _, s := range r.spans.Ended() {
		if s.Status().Code == codes.Error {
			descriptions[s.Name()+": "+s.Status().Description] = true
		}
		assertNoAddress(t, s.Name(), s.Status().Description)
		assertNoAddress(t, s.Name(), s.Attributes()...)
		for _, e := range s.Events() {
			assertNoAddress(t, s.Name()+" "+e.Name, e.Attributes...)
		}
	}
	assert.Equal(t, map[string]bool{
		"smtp.send: no recipient accepted": true,
		"smtp.send: 554 5.7.1":             true,
		"smtp.message: 554 5.7.1":          true,
	}, descriptions)
}

func assertNoAddress[T string | attribute.KeyValue](t *testing.T, where string, values ...T) {
	t.Helper()
	for _, v := range values {
		var s string
		switch v := any(v).(type) {
		case string:
			s = v
		case attribute.KeyValue:
			s = v.Value.String()
		default:
		}
		assert.NotContains(t, s, "@", where)
	}
}

// quotingSession rejects every message with a reply quoting the sender.
type quotingSession struct{ server.Session }

func (quotingSession) Data(_ context.Context, env *server.Envelope, r func() io.Reader) (string, error) {
	_, _ = io.Copy(io.Discard, r())
	return "", deltasmtp.NewStatus(554, deltasmtp.EnhancedCode{5, 7, 1}, "<"+env.From+"> rejected").Err()
}

// wrappingObserver wraps Telemetry and returns contexts derived from its own.
type wrappingObserver struct{ *otelsmtp.Telemetry }

type wrapKey struct{}

func (w wrappingObserver) ConnStart(ctx context.Context, c *server.Conn) context.Context {
	return context.WithValue(w.Telemetry.ConnStart(ctx, c), wrapKey{}, "conn")
}

func (w wrappingObserver) MessageStart(ctx context.Context, c *server.Conn, env *server.Envelope) context.Context {
	return context.WithValue(w.Telemetry.MessageStart(ctx, c, env), wrapKey{}, "message")
}

// An observer wrapping Telemetry may pass derived contexts to the End methods:
// the spans end and the active connections drop to 0.
func TestTelemetryWrapped(t *testing.T) {
	r := newRecorder(t)
	srv, addr := startServer(t, wrappingObserver{r.tel})
	_, err := mailer.Send(t.Context(), "alice@example.com", []string{"bob@example.com"}, eml,
		mailer.WithServerAddresses(addr), mailer.WithSecurity(mailer.SecurityPlain))
	require.NoError(t, err)
	require.NoError(t, srv.Shutdown(t.Context()))

	r.span(t, "smtp.session")
	r.span(t, "smtp.message")
	active := metricData[metricdata.Sum[int64]](t, r, "smtp.server.active_connections")
	require.Len(t, active.DataPoints, 1)
	assert.Equal(t, int64(0), active.DataPoints[0].Value)
}

// An End method given the context of another span (or one derived from it)
// ignores it, the other span isn't ended.
func TestTelemetryOtherSpanContext(t *testing.T) {
	r := newRecorder(t)
	ctx := r.tel.SendStart(t.Context(), nil, "", nil)
	derived := context.WithValue(ctx, wrapKey{}, "send")
	r.tel.DialEnd(derived, client.New(), nil)
	r.tel.ConnEnd(derived, nil, nil)
	r.tel.MessageEnd(derived, nil, 0, 0, nil)
	assert.Empty(t, r.spans.Ended())

	r.tel.SendEnd(derived, mailer.New(), mailer.Report{}, nil)
	r.span(t, "smtp.send")
}

// A mailer connecting in Session.Data, with the context of smtp.message,
// doesn't change that span: only smtp.send gets the TLS outcome.
func TestTelemetryConnectedInSession(t *testing.T) {
	r := newRecorder(t)
	_, upstream := startServer(t, nil)
	backend := testserver.NewBackend()
	srv := testserver.Standard(server.WithBackend(server.BackendFunc(
		func(ctx context.Context, c *server.Conn) (context.Context, server.Session, error) {
			_, s, err := backend.NewSession(ctx, c)
			return ctx, relaySession{Session: s, upstream: upstream, tel: r.tel}, err
		})), server.WithObserver(r.tel))
	l, err := srv.Listen()
	require.NoError(t, err)
	go func() { _ = srv.Serve(context.Background(), l) }()

	_, err = mailer.Send(t.Context(), "alice@example.com", []string{"bob@example.com"}, eml,
		mailer.WithServerAddresses(l.Addr().String()), mailer.WithSecurity(mailer.SecurityPlain))
	require.NoError(t, err)
	require.NoError(t, srv.Shutdown(t.Context()))

	message := r.span(t, "smtp.message")
	assert.Equal(t, codes.Unset, message.Status().Code)
	assert.Empty(t, attr(message.Attributes(), otelsmtp.TLSOutcomeKey).AsString())
	assert.False(t, hasEvent(message, "smtp.tls.fallback"))
	r.span(t, "smtp.dial") // the connection is observed
}

// relaySession connects to upstream in Data, with the context of smtp.message.
type relaySession struct {
	server.Session

	upstream string
	tel      *otelsmtp.Telemetry
}

func (s relaySession) Data(ctx context.Context, _ *server.Envelope, r func() io.Reader) (string, error) {
	_, _ = io.Copy(io.Discard, r())
	m := mailer.New(mailer.WithServerAddresses(s.upstream), mailer.WithSecurity(mailer.SecurityPreferStartTLS),
		mailer.WithObserver(s.tel))
	if err := m.Connect(ctx); err != nil {
		return "", err
	}
	return "relayed", m.Disconnect()
}

// The rejections are events of smtp.session, also if the backend returns a
// context with a span of its own.
func TestTelemetryRejectionWithBackendSpan(t *testing.T) {
	r := newRecorder(t)
	tracer := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(r.spans)).Tracer("backend")
	backend := testserver.NewBackend()
	backend.Rcpt = func(context.Context, string, *deltasmtp.RcptOptions) error { return errNoMailbox }
	srv := testserver.Standard(server.WithBackend(server.BackendFunc(
		func(ctx context.Context, c *server.Conn) (context.Context, server.Session, error) {
			ctx, span := tracer.Start(ctx, "backend.session")
			_, s, err := backend.NewSession(ctx, c)
			return ctx, endingSession{Session: s, span: span}, err
		})), server.WithObserver(r.tel))
	l, err := srv.Listen()
	require.NoError(t, err)
	go func() { _ = srv.Serve(context.Background(), l) }()

	_, err = mailer.Send(t.Context(), "alice@example.com", []string{"bob@example.com"}, eml,
		mailer.WithServerAddresses(l.Addr().String()), mailer.WithSecurity(mailer.SecurityPlain))
	require.NoError(t, err)
	require.NoError(t, srv.Shutdown(t.Context()))

	assert.True(t, hasEvent(r.span(t, "smtp.session"), "smtp.rejection"))
	assert.False(t, hasEvent(r.span(t, "backend.session"), "smtp.rejection"))
}

// endingSession ends the span of the backend with the session.
type endingSession struct {
	server.Session

	span trace.Span
}

func (s endingSession) Close(ctx context.Context, err error) {
	s.Session.Close(ctx, err)
	s.span.End()
}

// A reply code out of RFC 5321 is recorded as 0, a remote server can't create
// time series.
func TestTelemetryReplyCodeBounded(t *testing.T) {
	r := newRecorder(t)
	backend := testserver.NewBackend()
	backend.Rcpt = func(context.Context, string, *deltasmtp.RcptOptions) error {
		return deltasmtp.NewStatus(999, deltasmtp.EnhancedCode{5, 0, 0}, "odd").Err()
	}
	srv, addr := startServer(t, r.tel, server.WithBackend(backend))
	_, err := mailer.Send(t.Context(), "alice@example.com", []string{"bob@example.com"}, eml,
		mailer.WithServerAddresses(addr), mailer.WithSecurity(mailer.SecurityPlain), mailer.WithObserver(r.tel))
	require.NoError(t, err)
	require.NoError(t, srv.Shutdown(t.Context()))

	for _, name := range []string{"smtp.client.recipients", "smtp.server.rejections"} {
		sum := metricData[metricdata.Sum[int64]](t, r, name)
		for _, dp := range sum.DataPoints {
			if code, ok := dp.Attributes.Value(otelsmtp.ReplyCodeKey); ok {
				assert.Equal(t, int64(0), code.AsInt64(), name)
			}
		}
	}
	assert.True(t, strings.HasPrefix(r.span(t, "smtp.send").Status().Description, "no recipient"))
}
