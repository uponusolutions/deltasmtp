package otelsmtp_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/deltasmtp/client"
	"github.com/uponusolutions/deltasmtp/mailer"
	"github.com/uponusolutions/deltasmtp/otelsmtp"
	"github.com/uponusolutions/deltasmtp/server"
	"github.com/uponusolutions/deltasmtp/tester/testserver"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

func TestTelemetryRejectedMessage(t *testing.T) {
	r := newRecorder(t)
	backend := testserver.NewBackend()
	srv := testserver.Standard(server.WithBackend(server.BackendFunc(
		func(ctx context.Context, c *server.Conn) (context.Context, server.Session, error) {
			_, s, err := backend.NewSession(ctx, c)
			return ctx, rejectingSession{s}, err
		})), server.WithObserver(r.tel))
	l, err := srv.Listen()
	require.NoError(t, err)
	go func() { _ = srv.Serve(context.Background(), l) }()

	report, err := mailer.Send(t.Context(), "alice@example.com", []string{"bob@example.com"}, eml,
		mailer.WithServerAddresses(l.Addr().String()), mailer.WithSecurity(mailer.SecurityPlain),
		mailer.WithObserver(r.tel))
	require.NoError(t, err) // only for a failed MX lookup, the rejection is in Failures
	require.Len(t, report.Failures, 1)
	require.NoError(t, srv.Shutdown(t.Context()))

	message := r.span(t, "smtp.message")
	assert.Equal(t, codes.Error, message.Status().Code)
	assert.Equal(t, "smtp_reply", attr(message.Attributes(), "error.type").AsString())
	assert.Equal(t, int64(554), attr(message.Attributes(), otelsmtp.ReplyCodeKey).AsInt64())
	assert.Equal(t, codes.Error, r.span(t, "smtp.send").Status().Code)
}

// rejectingSession reads and rejects every message.
type rejectingSession struct{ server.Session }

func (rejectingSession) Data(_ context.Context, _ *server.Envelope, r func() io.Reader) (string, error) {
	_, _ = io.Copy(io.Discard, r())
	return "", errRejected
}

// A refused connection is counted with its reason.
func TestTelemetryRefused(t *testing.T) {
	r := newRecorder(t)
	_, addr := startServer(t, r.tel, server.WithMaxConnections(1))
	first, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", addr)
	require.NoError(t, err)
	defer func() { _ = first.Close() }()
	_, err = bufio.NewReader(first).ReadString('\n') // the greeting: first is admitted
	require.NoError(t, err)

	second, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", addr)
	require.NoError(t, err)
	defer func() { _ = second.Close() }()
	_, _ = io.ReadAll(second) // the refusal, closed

	assert.EventuallyWithT(t, func(c *assert.CollectT) {
		var rm metricdata.ResourceMetrics
		require.NoError(c, r.metrics.Collect(t.Context(), &rm))
		for _, sm := range rm.ScopeMetrics {
			for _, m := range sm.Metrics {
				if sum, ok := m.Data.(metricdata.Sum[int64]); ok && m.Name == "smtp.server.connections.refused" {
					require.Len(c, sum.DataPoints, 1)
					reason, _ := sum.DataPoints[0].Attributes.Value(otelsmtp.RefusalReasonKey)
					assert.Equal(c, "max_connections", reason.AsString())
					return
				}
			}
		}
		assert.Fail(c, "no refusal")
	}, 5*time.Second, 10*time.Millisecond)
}

// A message over the size limit ends the session: the 552 reply is a
// rejection, the message and connection fail with error.type limit.
func TestTelemetryLimit(t *testing.T) {
	r := newRecorder(t)
	srv, addr := startServer(t, r.tel, server.WithMaxMessageBytes(1024))
	// Of unknown size (no Len method), not rejected by SIZE before DATA.
	msg := func() io.Reader { return io.MultiReader(strings.NewReader(large)) }
	report, err := mailer.Send(t.Context(), "alice@example.com", []string{"bob@example.com"}, msg,
		mailer.WithServerAddresses(addr), mailer.WithSecurity(mailer.SecurityPlain),
		mailer.WithBasic(client.WithEnableCHUNKING(false)), mailer.WithObserver(r.tel))
	require.NoError(t, err)
	require.Len(t, report.Failures, 1)
	require.NoError(t, srv.Shutdown(t.Context()))

	assert.Equal(t, "limit", attr(r.span(t, "smtp.message").Attributes(), "error.type").AsString())
	assert.Equal(t, "limit", attr(r.span(t, "smtp.session").Attributes(), "error.type").AsString())
	rejections := metricData[metricdata.Sum[int64]](t, r, "smtp.server.rejections")
	require.Len(t, rejections.DataPoints, 1)
	cmd, _ := rejections.DataPoints[0].Attributes.Value(otelsmtp.CommandKey)
	code, _ := rejections.DataPoints[0].Attributes.Value(otelsmtp.ReplyCodeKey)
	assert.Equal(t, "DATA 552", fmt.Sprint(cmd.AsString(), " ", code.AsInt64()))

	// The metrics have error.type as well.
	for _, name := range []string{"smtp.server.message.duration", "smtp.server.connection.duration"} {
		h := metricData[metricdata.Histogram[float64]](t, r, name)
		require.Len(t, h.DataPoints, 1, name)
		errorType, _ := h.DataPoints[0].Attributes.Value("error.type")
		assert.Equal(t, "limit", errorType.AsString(), name)
	}
}

// panicSession panics in Data after reading the message.
type panicSession struct{ server.BaseSession }

func (panicSession) Rcpt(context.Context, string, *deltasmtp.RcptOptions) error { return nil }

func (panicSession) Data(_ context.Context, _ *server.Envelope, r func() io.Reader) (string, error) {
	_, _ = io.Copy(io.Discard, r())
	panic("backend bug")
}

// A panic of Session.Data ends the spans smtp.message and smtp.session with error.type panic.
func TestTelemetryPanic(t *testing.T) {
	r := newRecorder(t)
	srv, addr := startServer(t, r.tel, server.WithBackend(server.BackendFunc(
		func(ctx context.Context, _ *server.Conn) (context.Context, server.Session, error) {
			return ctx, panicSession{}, nil
		})))
	_, err := mailer.Send(t.Context(), "alice@example.com", []string{"bob@example.com"}, eml,
		mailer.WithServerAddresses(addr), mailer.WithSecurity(mailer.SecurityPlain))
	require.NoError(t, err)
	require.NoError(t, srv.Shutdown(t.Context()))

	assert.Equal(t, "panic", attr(r.span(t, "smtp.message").Attributes(), "error.type").AsString())
	assert.Equal(t, "panic", attr(r.span(t, "smtp.session").Attributes(), "error.type").AsString())
	h := metricData[metricdata.Histogram[float64]](t, r, "smtp.server.message.duration")
	require.Len(t, h.DataPoints, 1)
	errorType, _ := h.DataPoints[0].Attributes.Value("error.type")
	assert.Equal(t, "panic", errorType.AsString())
}

// A refusal with an error ConnRefused doesn't know is counted as _OTHER.
func TestTelemetryRefusedUnknown(t *testing.T) {
	r := newRecorder(t)
	r.tel.ConnRefused(t.Context(), nil, errors.New("unknown"))
	sum := metricData[metricdata.Sum[int64]](t, r, "smtp.server.connections.refused")
	require.Len(t, sum.DataPoints, 1)
	reason, _ := sum.DataPoints[0].Attributes.Value(otelsmtp.RefusalReasonKey)
	assert.Equal(t, "_OTHER", reason.AsString())
}
