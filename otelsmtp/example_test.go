package otelsmtp_test

import (
	"context"
	"fmt"
	"io"
	"log"
	"log/slog"
	"slices"

	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/deltasmtp/client"
	"github.com/uponusolutions/deltasmtp/mailer"
	"github.com/uponusolutions/deltasmtp/otelsmtp"
	"github.com/uponusolutions/deltasmtp/server"
	"go.opentelemetry.io/otel"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

// A server, a mailer and a client recording traces and metrics with the
// OpenTelemetry SDK. Configure the exporters of the providers, e.g. OTLP, as
// usual; without the options New uses the global providers.
func Example() {
	tp := sdktrace.NewTracerProvider()
	mp := sdkmetric.NewMeterProvider()
	defer func() {
		_ = tp.Shutdown(context.Background())
		_ = mp.Shutdown(context.Background())
	}()

	// One Telemetry observes any number of servers, mailers and clients.
	tel, err := otelsmtp.New(otelsmtp.WithTracerProvider(tp), otelsmtp.WithMeterProvider(mp))
	if err != nil {
		log.Fatal(err)
	}

	// Server: a span per connection and message, the backend gets their contexts.
	srv := server.New(server.WithBackend(&backend{tracer: otel.Tracer("example.com/mailstore")}),
		server.WithObserver(tel))
	go func() { _ = srv.ListenAndServe(context.Background()) }()
	defer func() { _ = srv.Shutdown(context.Background()) }()

	// Mailer: a span per mail and server. The Telemetry is a client.Observer as
	// well, so the connections of the mailer are observed too.
	_, err = mailer.Send(context.Background(), "alice@example.com", []string{"bob@example.org"},
		"Subject: Hello\r\n\r\nHi Bob\r\n", mailer.WithObserver(tel))
	if err != nil {
		log.Print(err)
	}

	// Client: only connecting is observed, its commands have no context.
	c := client.New(client.WithObserver(tel))
	if err := c.Dial(context.Background(), "mail.example.org:25"); err != nil {
		log.Print(err)
	}
	defer func() { _ = c.Quit() }()
}

// A runnable version of Example on the loopback interface: the spans and
// metrics a server, a mailer and a client record for two mails.
func Example_spansAndMetrics() {
	spans := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))
	metrics := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(metrics))

	tel, err := otelsmtp.New(otelsmtp.WithTracerProvider(tp), otelsmtp.WithMeterProvider(mp))
	if err != nil {
		log.Fatal(err)
	}

	// The server, its backend starts a span "store" in Session.Data.
	srv := server.New(
		server.WithAddr("127.0.0.1:0"),
		server.WithBackend(&backend{tracer: tp.Tracer("example.com/mailstore")}),
		server.WithObserver(tel),
		server.WithLogger(slog.New(slog.DiscardHandler)),
	)
	l, err := srv.Listen()
	if err != nil {
		log.Fatal(err)
	}
	go func() { _ = srv.Serve(context.Background(), l) }()
	addr := l.Addr().String()

	// The spans of the application: mailer and client spans are its children.
	ctx, app := tp.Tracer("example.com/app").Start(context.Background(), "app")

	// A mail with the mailer.
	_, err = mailer.Send(ctx, "alice@example.com", []string{"bob@example.org"},
		"Subject: Hello\r\n\r\nHi Bob\r\n",
		mailer.WithServerAddresses(addr),
		mailer.WithSecurity(mailer.SecurityPlain), // the example server has no TLS certificate
		mailer.WithObserver(tel))
	if err != nil {
		log.Fatal(err)
	}

	// A mail with the client. Without pipelining every command returns its
	// reply, with it they come from the …Response methods.
	c := client.New(client.WithObserver(tel), client.WithEnablePIPELINING(false))
	if err := c.Dial(ctx, addr); err != nil {
		log.Fatal(err)
	}
	if err := sendWithClient(c); err != nil {
		log.Fatal(err)
	}
	app.End()

	// Shutdown waits for the connections, their spans have ended then.
	if err := srv.Shutdown(context.Background()); err != nil {
		log.Fatal(err)
	}

	fmt.Println("spans (parent > span):")
	printSpans(spans.Ended())
	fmt.Println("metrics:")
	printMetrics(metrics)

	// Output:
	// spans (parent > span):
	//   - > app (internal)
	//   - > smtp.session (server)
	//   - > smtp.session (server)
	//   app > smtp.dial (client)
	//   app > smtp.send (client)
	//   smtp.message > store (internal)
	//   smtp.message > store (internal)
	//   smtp.send > smtp.dial (internal)
	//   smtp.session > smtp.message (internal)
	//   smtp.session > smtp.message (internal)
	// metrics:
	//   smtp.client.active_connections
	//   smtp.client.connection.duration
	//   smtp.client.connections
	//   smtp.client.dial.duration
	//   smtp.client.message.reply.duration
	//   smtp.client.message.size
	//   smtp.client.message.transfer.duration
	//   smtp.client.recipients
	//   smtp.client.send.duration
	//   smtp.server.active_connections
	//   smtp.server.connection.duration
	//   smtp.server.message.duration
	//   smtp.server.message.recipients
	//   smtp.server.message.size
	//   smtp.server.message.transfer.duration
}

// sendWithClient sends a mail with c and quits.
func sendWithClient(c *client.Client) error {
	if err := c.Mail("carol@example.com", nil); err != nil {
		return err
	}
	if err := c.Rcpt("dave@example.org", nil); err != nil {
		return err
	}
	w, err := c.Content(0)
	if err != nil {
		return err
	}
	if _, err := io.WriteString(w, "Subject: Hi\r\n\r\nHi Dave\r\n"); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return c.Quit()
}

// printSpans prints "parent > name (kind)" of the spans, sorted: the order
// they ended in depends on the goroutines.
func printSpans(ended []sdktrace.ReadOnlySpan) {
	names := map[trace.SpanID]string{}
	for _, s := range ended {
		names[s.SpanContext().SpanID()] = s.Name()
	}
	var lines []string
	for _, s := range ended {
		parent := "-"
		if s.Parent().IsValid() {
			parent = names[s.Parent().SpanID()]
		}
		lines = append(lines, fmt.Sprintf("  %s > %s (%s)", parent, s.Name(), s.SpanKind()))
	}
	slices.Sort(lines)
	for _, l := range lines {
		fmt.Println(l)
	}
}

// printMetrics prints the names of the metrics recorded, sorted.
func printMetrics(reader *sdkmetric.ManualReader) {
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		log.Fatal(err)
	}
	var names []string
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			names = append(names, "  "+m.Name)
		}
	}
	slices.Sort(names)
	for _, n := range names {
		fmt.Println(n)
	}
}

type backend struct{ tracer trace.Tracer }

func (b *backend) NewSession(ctx context.Context, _ *server.Conn) (context.Context, server.Session, error) {
	return ctx, &session{tracer: b.tracer}, nil
}

type session struct {
	server.BaseSession

	tracer trace.Tracer
}

// Rcpt accepts every recipient, a real backend checks its mailboxes.
func (*session) Rcpt(context.Context, string, *deltasmtp.RcptOptions) error { return nil }

// Data gets the context of the span smtp.message: a span started from it, e.g.
// storing the message, is its child.
func (s *session) Data(ctx context.Context, _ *server.Envelope, r func() io.Reader) (string, error) {
	ctx, span := s.tracer.Start(ctx, "store")
	defer span.End()
	return store(ctx, r())
}

func store(_ context.Context, r io.Reader) (string, error) {
	_, err := io.Copy(io.Discard, r)
	return "queue-id", err
}
