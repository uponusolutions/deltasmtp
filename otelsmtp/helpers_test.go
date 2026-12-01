package otelsmtp_test

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/deltasmtp/otelsmtp"
	"github.com/uponusolutions/deltasmtp/server"
	"github.com/uponusolutions/deltasmtp/tester/testserver"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

const eml = "From: alice@example.com\r\nSubject: test\r\n\r\nHello\r\n"

// large is a message of 128 KiB and more, recorded in the transfer rate metrics.
var large = eml + strings.Repeat("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcd\r\n", 2048)

type recorder struct {
	spans   *tracetest.SpanRecorder
	metrics *sdkmetric.ManualReader
	tel     *otelsmtp.Telemetry
}

func newRecorder(t testing.TB) *recorder {
	r := &recorder{spans: tracetest.NewSpanRecorder(), metrics: sdkmetric.NewManualReader()}
	tel, err := otelsmtp.New(
		otelsmtp.WithTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(r.spans))),
		otelsmtp.WithMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(r.metrics))),
	)
	require.NoError(t, err)
	r.tel = tel
	return r
}

// span returns the ended span named name, there has to be exactly one.
func (r *recorder) span(t *testing.T, name string) sdktrace.ReadOnlySpan {
	t.Helper()
	var found []sdktrace.ReadOnlySpan
	for _, s := range r.spans.Ended() {
		if s.Name() == name {
			found = append(found, s)
		}
	}
	require.Len(t, found, 1, name)
	return found[0]
}

// metricData returns the data of the metric named name.
func metricData[T metricdata.Aggregation](t *testing.T, r *recorder, name string) T {
	t.Helper()
	var rm metricdata.ResourceMetrics
	require.NoError(t, r.metrics.Collect(t.Context(), &rm))
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name == name {
				data, ok := m.Data.(T)
				require.True(t, ok, "%s is a %T", name, m.Data)
				return data
			}
		}
	}
	require.Failf(t, "metric not found", name)
	var zero T
	return zero
}

// hasMetric reports whether the metric named name has been recorded.
func hasMetric(t *testing.T, r *recorder, name string) bool {
	t.Helper()
	var rm metricdata.ResourceMetrics
	require.NoError(t, r.metrics.Collect(t.Context(), &rm))
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name == name {
				return true
			}
		}
	}
	return false
}

func attr(attrs []attribute.KeyValue, key attribute.Key) attribute.Value {
	for _, a := range attrs {
		if a.Key == key {
			return a.Value
		}
	}
	return attribute.Value{}
}

// startServer starts a server observed by tel, rejecting the recipient
// bad@example.com. Shutdown waits for its connections.
func startServer(t testing.TB, tel server.Observer, opts ...server.Option) (*server.Server, string) {
	t.Helper()
	backend := testserver.NewBackend()
	backend.Rcpt = func(_ context.Context, to string, _ *deltasmtp.RcptOptions) error {
		if to == "bad@example.com" {
			return errNoMailbox
		}
		return nil
	}
	// opts last, they replace the defaults.
	srv := testserver.Standard(append([]server.Option{
		server.WithBackend(backend), server.WithObserver(tel),
		server.WithMaxTransactions(0),
	}, opts...)...)
	l, err := srv.Listen()
	require.NoError(t, err)
	go func() { _ = srv.Serve(context.Background(), l) }()
	t.Cleanup(func() { _ = srv.Close() })
	return srv, l.Addr().String()
}

var (
	errNoMailbox = deltasmtp.NewStatus(550, deltasmtp.EnhancedCode{5, 1, 1}, "No such user").Err()
	errRejected  = deltasmtp.NewStatus(554, deltasmtp.EnhancedCode{5, 7, 1}, "Rejected").Err()
)
