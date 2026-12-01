package otelsmtp_test

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/uponusolutions/deltasmtp/mailer"
	"github.com/uponusolutions/deltasmtp/otelsmtp"
	"github.com/uponusolutions/deltasmtp/server"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
)

// discardSpans is a span exporter that drops the spans, like a fast collector.
type discardSpans struct{ n atomic.Int64 }

func (d *discardSpans) ExportSpans(_ context.Context, spans []sdktrace.ReadOnlySpan) error {
	d.n.Add(int64(len(spans)))
	return nil
}

func (*discardSpans) Shutdown(context.Context) error { return nil }

// discardMetrics is a metric exporter that drops the metrics.
type discardMetrics struct{}

func (discardMetrics) Temporality(k sdkmetric.InstrumentKind) metricdata.Temporality {
	return sdkmetric.DefaultTemporalitySelector(k)
}

func (discardMetrics) Aggregation(k sdkmetric.InstrumentKind) sdkmetric.Aggregation {
	return sdkmetric.DefaultAggregationSelector(k)
}

func (discardMetrics) Export(context.Context, *metricdata.ResourceMetrics) error { return nil }
func (discardMetrics) ForceFlush(context.Context) error                          { return nil }
func (discardMetrics) Shutdown(context.Context) error                            { return nil }

// production returns a Telemetry set up like in production: spans sampled with
// ratio (0 for no traces at all) and exported in batches, metrics exported
// periodically. stop shuts the providers down.
func production(tb testing.TB, ratio float64) (tel *otelsmtp.Telemetry, spans *discardSpans, stop func()) {
	tb.Helper()
	spans = &discardSpans{}
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(
		sdkmetric.NewPeriodicReader(discardMetrics{}, sdkmetric.WithInterval(time.Second))))
	opts := []otelsmtp.Option{otelsmtp.WithMeterProvider(mp)}
	var tp *sdktrace.TracerProvider
	if ratio > 0 {
		tp = sdktrace.NewTracerProvider(sdktrace.WithBatcher(spans),
			sdktrace.WithSampler(sdktrace.ParentBased(sdktrace.TraceIDRatioBased(ratio))))
		opts = append(opts, otelsmtp.WithTracerProvider(tp))
	} else {
		opts = append(opts, otelsmtp.WithTracerProvider(tracenoop.NewTracerProvider()))
	}
	tel, err := otelsmtp.New(opts...)
	require.NoError(tb, err)
	return tel, spans, func() {
		if tp != nil {
			_ = tp.Shutdown(context.Background())
		}
		_ = mp.Shutdown(context.Background())
	}
}

var loadConfigs = []struct {
	name  string
	tel   bool
	ratio float64
}{
	{"None", false, 0},
	{"Metrics", true, 0},
	{"Metrics+Traces10%", true, 0.1},
	{"Metrics+Traces100%", true, 1},
}

// BenchmarkParallel sends mails from as many mailers as GOMAXPROCS at once to
// one server, client and server observed by one Telemetry set up like in
// production. mails/s is the throughput of the whole system.
func BenchmarkParallel(b *testing.B) {
	for _, size := range []struct {
		name string
		msg  string
	}{{"Small", eml}, {"Large", large}} {
		for _, lc := range loadConfigs {
			b.Run(size.name+"/"+lc.name, func(b *testing.B) {
				var tel *otelsmtp.Telemetry
				if lc.tel {
					var stop func()
					tel, _, stop = production(b, lc.ratio)
					defer stop()
				}
				addr := loadServer(b, tel)
				b.ReportAllocs()
				b.ResetTimer()
				start := time.Now()
				b.RunParallel(func(pb *testing.PB) {
					m := loadMailer(addr, tel)
					defer func() { _ = m.Disconnect() }()
					rcpts := []string{"bob@example.com"}
					for pb.Next() {
						if _, err := m.Send(context.Background(), "alice@example.com", rcpts, size.msg); err != nil {
							b.Error(err)
							return
						}
					}
				})
				b.ReportMetric(float64(b.N)/time.Since(start).Seconds(), "mails/s")
			})
		}
	}
}

// loadServer starts a server without connection limits, observed by tel if not nil.
func loadServer(tb testing.TB, tel *otelsmtp.Telemetry) string {
	tb.Helper()
	opts := []server.Option{server.WithMaxConnectionsPerIP(0), server.WithMaxConnections(0)}
	if tel != nil {
		opts = append(opts, server.WithObserver(tel))
	}
	_, addr := startServer(tb, nilObserver(tel), opts...)
	return addr
}

func loadMailer(addr string, tel *otelsmtp.Telemetry) *mailer.Mailer {
	opts := []mailer.Option{
		mailer.WithServerAddresses(addr), mailer.WithSecurity(mailer.SecurityPlain), mailer.WithMaxTransactions(0),
	}
	if tel != nil {
		opts = append(opts, mailer.WithObserver(tel))
	}
	return mailer.New(opts...)
}

// TestSoak sends many mails in parallel with all traces and metrics and checks
// that neither memory nor goroutines grow: nothing is kept per mail or
// connection. It runs with OTELSMTP_SOAK set to the number of mails, e.g.
//
//	OTELSMTP_SOAK=200000 go test -run Soak -v .
func TestSoak(t *testing.T) {
	total, _ := strconv.Atoi(os.Getenv("OTELSMTP_SOAK"))
	if total <= 0 {
		t.Skip("set OTELSMTP_SOAK to the number of mails")
	}
	tel, spans, stop := production(t, 1)
	defer stop()
	addr := loadServer(t, tel)

	const workers = 64
	send := func(n int) {
		var wg sync.WaitGroup
		for w := range workers {
			wg.Go(func() {
				m := loadMailer(addr, tel)
				defer func() { _ = m.Disconnect() }()
				rcpts := []string{"bob@example.com"}
				for i := w; i < n; i += workers {
					if i%100 == 0 { // a new connection now and then
						_ = m.Disconnect()
					}
					if _, err := m.Send(context.Background(), "alice@example.com", rcpts, eml); err != nil {
						t.Error(err)
						return
					}
				}
			})
		}
		wg.Wait()
	}
	heap := func() uint64 {
		time.Sleep(1500 * time.Millisecond) // the batches and the connections end
		runtime.GC()                        //nolint:revive // the heap of live objects is measured, not the garbage
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		return ms.HeapAlloc
	}

	send(total / 10) // warm up: pools, buffers, aggregations
	heapBefore, goroutinesBefore := heap(), runtime.NumGoroutine()
	start := time.Now()
	send(total)
	elapsed := time.Since(start)
	heapAfter, goroutinesAfter := heap(), runtime.NumGoroutine()

	t.Logf("%d mails in %v: %.0f mails/s, %d spans exported", total, elapsed.Round(time.Millisecond),
		float64(total)/elapsed.Seconds(), spans.n.Load())
	t.Logf("heap %s -> %s, goroutines %d -> %d", mib(heapBefore), mib(heapAfter), goroutinesBefore, goroutinesAfter)
	assert.Less(t, heapAfter, heapBefore+8<<20, "the heap grows with the mails")
	assert.LessOrEqual(t, goroutinesAfter, goroutinesBefore+2, "goroutines leak")
}

func mib(n uint64) string { return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20)) }
