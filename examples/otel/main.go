// Otel runs a deltasmtp server and sends mails to it with a Mailer, both
// observed by otelsmtp: traces and metrics are exported with the OpenTelemetry
// SDK.
//
// Without configuration the spans and metrics are printed to stdout:
//
//	cd examples/otel && go run .
//
// With OTEL_EXPORTER_OTLP_ENDPOINT they are exported with OTLP over HTTP, e.g.
// to a local Jaeger (https://www.jaegertracing.io/), the standard OTEL_*
// variables configure the exporters and the resource:
//
//	docker run --rm -p 16686:16686 -p 4318:4318 jaegertracing/jaeger
//	OTEL_EXPORTER_OTLP_ENDPOINT=http://localhost:4318 OTEL_METRICS_EXPORTER=none go run .
//
// It is a module of its own: neither deltasmtp nor otelsmtp depend on the SDK.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/deltasmtp/mailer"
	"github.com/uponusolutions/deltasmtp/otelsmtp"
	"github.com/uponusolutions/deltasmtp/server"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/exporters/stdout/stdoutmetric"
	"go.opentelemetry.io/otel/exporters/stdout/stdouttrace"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

func main() {
	mails := flag.Int("mails", 3, "number of mails to send")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := run(ctx, logger, *mails); err != nil {
		logger.Error("failed", slog.Any("err", err))
		os.Exit(1)
	}
}

func run(ctx context.Context, logger *slog.Logger, mails int) (err error) {
	tp, mp, err := newProviders(ctx)
	if err != nil {
		return err
	}
	// Shutdown exports what is left: the spans and metrics of the last mails.
	defer func() {
		err = errors.Join(err, tp.Shutdown(context.Background()), mp.Shutdown(context.Background()))
	}()

	// One Telemetry observes the server and the mailer.
	tel, err := otelsmtp.New(otelsmtp.WithTracerProvider(tp), otelsmtp.WithMeterProvider(mp))
	if err != nil {
		return err
	}

	// The server: a span smtp.session per connection, smtp.message per message.
	srv := server.New(
		server.WithAddr("127.0.0.1:0"),
		server.WithLogger(logger),
		server.WithBackend(&backend{domain: "example.org", tracer: tp.Tracer("example/mailstore")}),
		server.WithObserver(tel),
	)
	l, err := srv.Listen()
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	go func() { _ = srv.Serve(ctx, l) }()
	// Shutdown waits for the connections: their spans have ended before the
	// providers shut down.
	defer func() { err = errors.Join(err, srv.Shutdown(context.Background())) }()

	// The mailer: a span smtp.send per mail, smtp.dial per connection. It
	// keeps its connection, the mails share it.
	m := mailer.New(
		mailer.WithServerAddresses(l.Addr().String()),
		mailer.WithSecurity(mailer.SecurityPlain), // the example server has no certificate
		mailer.WithObserver(tel),
	)
	defer func() { _ = m.Disconnect() }()

	tracer := tp.Tracer("example/app")
	for i := range mails {
		if err := send(ctx, tracer, m, i+1); err != nil {
			return err
		}
	}
	return nil
}

// send sends a mail in a span of the application: smtp.send is its child. The
// server rejects nobody@example.net, the span smtp.session records the
// rejection as an event, the metric smtp.client.recipients counts it as
// permanent.
func send(ctx context.Context, tracer trace.Tracer, m *mailer.Mailer, n int) error {
	ctx, span := tracer.Start(ctx, "notify", trace.WithAttributes(attribute.Int("mail", n)))
	defer span.End()

	from := "alice@example.com"
	rcpts := []string{"bob@example.org", "nobody@example.net"}
	msg := fmt.Sprintf("From: %s\r\nSubject: Mail %d\r\n\r\nHello!\r\n", from, n)

	report, err := m.Send(ctx, from, rcpts, msg)
	if err != nil {
		return fmt.Errorf("send: %w", err)
	}
	for _, r := range report.Responses {
		fmt.Fprintf(os.Stderr, "mail %d to %v: %d %s\n", n, r.Rcpts, r.Status.Code, r.Status.Text())
	}
	for _, f := range report.Failures {
		fmt.Fprintf(os.Stderr, "mail %d rejected %v: %v\n", n, f.Rcpts, f.Error)
	}
	return nil
}

// newProviders returns the providers exporting with OTLP over HTTP if
// OTEL_EXPORTER_OTLP_ENDPOINT is set, else to stdout.
func newProviders(ctx context.Context) (*sdktrace.TracerProvider, *sdkmetric.MeterProvider, error) {
	// OTEL_SERVICE_NAME and OTEL_RESOURCE_ATTRIBUTES override the service name.
	res, err := resource.New(ctx,
		resource.WithAttributes(attribute.String("service.name", "deltasmtp-example")),
		resource.WithFromEnv(),
		resource.WithTelemetrySDK(),
	)
	if err != nil {
		return nil, nil, fmt.Errorf("resource: %w", err)
	}

	var (
		spans   sdktrace.SpanExporter
		metrics sdkmetric.Exporter
	)
	if os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") != "" {
		spans, err = otlptracehttp.New(ctx)
		if err == nil {
			metrics, err = otlpmetrichttp.New(ctx)
		}
	} else {
		spans, err = stdouttrace.New(stdouttrace.WithPrettyPrint())
		if err == nil {
			metrics, err = stdoutmetric.New(stdoutmetric.WithPrettyPrint())
		}
	}
	if err != nil {
		return nil, nil, fmt.Errorf("exporter: %w", err)
	}

	tp := sdktrace.NewTracerProvider(sdktrace.WithBatcher(spans), sdktrace.WithResource(res))
	mp := sdkmetric.NewMeterProvider(
		sdkmetric.WithReader(sdkmetric.NewPeriodicReader(metrics)),
		sdkmetric.WithResource(res),
	)
	// Libraries without an explicit provider use the global ones.
	otel.SetTracerProvider(tp)
	otel.SetMeterProvider(mp)
	return tp, mp, nil
}

// backend accepts mail for one domain.
type backend struct {
	domain string
	tracer trace.Tracer
	queued atomic.Uint64 // numbers the messages
}

// NewSession gets the context of the span smtp.session.
func (b *backend) NewSession(ctx context.Context, _ *server.Conn) (context.Context, server.Session, error) {
	return ctx, &session{backend: b}, nil
}

type session struct {
	server.BaseSession

	backend *backend
}

// errNoSuchUser rejects recipients of other domains.
var errNoSuchUser = deltasmtp.NewStatus(550, deltasmtp.EnhancedCode{5, 1, 1}, "No such user here").Err()

func (s *session) Rcpt(_ context.Context, to string, _ *deltasmtp.RcptOptions) error {
	_, domain, _ := strings.CutLast(to, "@") // a quoted local part may contain '@'
	if !strings.EqualFold(domain, s.backend.domain) {
		return errNoSuchUser
	}
	return nil
}

// Data gets the context of the span smtp.message: the span store is its child.
func (s *session) Data(ctx context.Context, env *server.Envelope, r func() io.Reader) (string, error) {
	_, span := s.backend.tracer.Start(ctx, "store",
		trace.WithAttributes(attribute.Int("recipients", len(env.Rcpts))))
	defer span.End()

	n, err := io.Copy(io.Discard, r())
	if err != nil {
		// e.g. too large: the server needs the reader's error as it is.
		span.RecordError(err)
		return "", err
	}
	span.SetAttributes(attribute.Int64("size", n))
	return strconv.FormatUint(s.backend.queued.Add(1), 10), nil
}
