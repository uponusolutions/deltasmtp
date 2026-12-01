package otelsmtp_test

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/uponusolutions/deltasmtp/mailer"
	"github.com/uponusolutions/deltasmtp/otelsmtp"
	"github.com/uponusolutions/deltasmtp/server"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
)

// BenchmarkSend sends a mail per iteration on one connection, observed by the
// client and the server, compared with no observer.
func BenchmarkSend(b *testing.B) {
	noop, err := otelsmtp.New(otelsmtp.WithTracerProvider(tracenoop.NewTracerProvider()),
		otelsmtp.WithMeterProvider(metricnoop.NewMeterProvider()))
	require.NoError(b, err)
	sdk, err := otelsmtp.New(
		otelsmtp.WithTracerProvider(sdktrace.NewTracerProvider(
			sdktrace.WithSpanProcessor(tracetest.NewSpanRecorder()))), // keeps every span, the memory grows
		otelsmtp.WithMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(sdkmetric.NewManualReader()))))
	require.NoError(b, err)
	unsampled, err := otelsmtp.New(
		otelsmtp.WithTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.NeverSample()))),
		otelsmtp.WithMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(sdkmetric.NewManualReader()))))
	require.NoError(b, err)

	for _, bc := range []struct {
		name string
		tel  *otelsmtp.Telemetry
	}{{"None", nil}, {"Noop", noop}, {"SDK", sdk}, {"SDKNotSampled", unsampled}} {
		b.Run(bc.name, func(b *testing.B) {
			var serverOpts []server.Option
			mailerOpts := []mailer.Option{mailer.WithSecurity(mailer.SecurityPlain)}
			if bc.tel != nil {
				serverOpts = append(serverOpts, server.WithObserver(bc.tel))
				mailerOpts = append(mailerOpts, mailer.WithObserver(bc.tel))
			}
			_, addr := startServer(b, nilObserver(bc.tel), serverOpts...)
			m := mailer.New(append(mailerOpts, mailer.WithServerAddresses(addr))...)
			defer func() { _ = m.Disconnect() }()
			rcpts := []string{"bob@example.com"}

			b.ReportAllocs()
			for b.Loop() {
				if _, err := m.Send(b.Context(), "alice@example.com", rcpts, eml); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// nilObserver returns tel as server.Observer, a nil interface for nil.
func nilObserver(tel *otelsmtp.Telemetry) server.Observer {
	if tel == nil {
		return nil
	}
	return tel
}
