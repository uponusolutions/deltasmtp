package otelsmtp

import (
	"context"
	"errors"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/deltasmtp/client"
	"github.com/uponusolutions/deltasmtp/mailer"
	"github.com/uponusolutions/deltasmtp/server"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
	"go.opentelemetry.io/otel/trace"
)

// ScopeName is the instrumentation scope of the tracer and meter.
const ScopeName = "github.com/uponusolutions/deltasmtp/otelsmtp"

type config struct {
	tracerProvider trace.TracerProvider
	meterProvider  metric.MeterProvider
}

// Option is an option of New.
type Option func(*config)

// WithTracerProvider sets the provider of the tracer. Defaults to the global
// one (otel.GetTracerProvider), nil uses it as well.
func WithTracerProvider(provider trace.TracerProvider) Option {
	return func(c *config) {
		c.tracerProvider = provider
	}
}

// WithMeterProvider sets the provider of the meter. Defaults to the global one
// (otel.GetMeterProvider), nil uses it as well.
func WithMeterProvider(provider metric.MeterProvider) Option {
	return func(c *config) {
		c.meterProvider = provider
	}
}

// Telemetry records traces and metrics of a client, mailer or server, see the
// package documentation. It is safe for concurrent use, a single Telemetry can
// observe any number of them.
type Telemetry struct {
	// The methods added to the observers by a later deltasmtp do nothing, until
	// a release of otelsmtp implements them: an application can update
	// deltasmtp alone.
	serverNop //nolint:unused // for methods added later, see Compatibility
	clientNop //nolint:unused // for methods added later, see Compatibility
	mailerNop //nolint:unused // for methods added later, see Compatibility

	tracer trace.Tracer
	id     uint16 // tells its started contexts from those of another Telemetry
	key    any    // startedKey(id), boxed once: a lookup doesn't allocate

	activeConns     metric.Int64UpDownCounter
	connDuration    metric.Float64Histogram
	messageDuration metric.Float64Histogram
	messageSize     metric.Int64Histogram
	rejections      metric.Int64Counter
	dialDuration    metric.Float64Histogram
	sendDuration    metric.Float64Histogram
	recipients      metric.Int64Counter

	refused         metric.Int64Counter
	messageRcpts    metric.Int64Histogram
	messageTransfer metric.Float64Histogram
	messageRate     metric.Float64Histogram
	clientConns     metric.Int64Counter
	clientSize      metric.Int64Histogram
	clientTransfer  metric.Float64Histogram
	clientReply     metric.Float64Histogram
	clientRate      metric.Float64Histogram
	clientActive    metric.Int64UpDownCounter
	clientConnTime  metric.Float64Histogram

	// Precomputed options of the measurements, passed as slices so a
	// measurement doesn't allocate its variadic options.
	errorOpts [len(errorTypes)][]metric.RecordOption // by the index of error.type
	accepted  []metric.AddOption                     // smtp.recipient.outcome
	temporary []metric.AddOption
	permanent []metric.AddOption
	refusals  [len(refusalReasons)][]metric.AddOption // smtp.refusal.reason
	outcomes  map[string][]metric.AddOption           // smtp.tls.outcome
	rejected  rejectionOpts                           // smtp.command and smtp.reply.code
}

// lastID is the id of the last Telemetry created. Ids repeat after 65536, two
// Telemetry with the same one would have to observe the same thing as well.
var lastID atomic.Uint32

// Aliases of the NopObserver types embedded in Telemetry: the name of an
// embedded field is the type name, three NopObserver would collide.
type (
	serverNop = server.NopObserver //nolint:unused // embedded in Telemetry
	clientNop = client.NopObserver //nolint:unused // embedded in Telemetry
	mailerNop = mailer.NopObserver //nolint:unused // embedded in Telemetry
)

var (
	_ server.Observer = (*Telemetry)(nil)
	_ client.Observer = (*Telemetry)(nil)
	_ mailer.Observer = (*Telemetry)(nil)
)

// New returns a Telemetry recording with the providers of opts.
func New(opts ...Option) (*Telemetry, error) {
	var cfg config
	for _, o := range opts {
		o(&cfg)
	}
	if cfg.tracerProvider == nil {
		cfg.tracerProvider = otel.GetTracerProvider()
	}
	if cfg.meterProvider == nil {
		cfg.meterProvider = otel.GetMeterProvider()
	}

	id := uint16(lastID.Add(1)) //nolint:gosec // wrapping around is fine, see lastID
	t := &Telemetry{
		tracer: cfg.tracerProvider.Tracer(ScopeName, trace.WithSchemaURL(semconv.SchemaURL)),
		id:     id,
		key:    startedKey(id),
	}
	if err := t.newInstruments(cfg.meterProvider.Meter(ScopeName, metric.WithSchemaURL(semconv.SchemaURL))); err != nil {
		return nil, err
	}

	for i, errorType := range errorTypes {
		var set attribute.Set
		if errorType != "" {
			set = attribute.NewSet(semconv.ErrorTypeKey.String(errorType))
		}
		t.errorOpts[i] = []metric.RecordOption{metric.WithAttributeSet(set)}
	}
	outcome := func(value string) []metric.AddOption {
		return []metric.AddOption{metric.WithAttributeSet(attribute.NewSet(RecipientOutcomeKey.String(value)))}
	}
	t.accepted, t.temporary, t.permanent = outcome("accepted"), outcome("temporary"), outcome("permanent")

	addOpts := func(kv attribute.KeyValue) []metric.AddOption {
		return []metric.AddOption{metric.WithAttributeSet(attribute.NewSet(kv))}
	}
	for i, reason := range refusalReasons {
		t.refusals[i] = addOpts(RefusalReasonKey.String(reason))
	}
	t.outcomes = make(map[string][]metric.AddOption)
	for _, o := range []string{outcomeTLS, outcomePlain, outcomeNoSTARTTLS, outcomeSTARTTLSFailed} {
		t.outcomes[o] = addOpts(TLSOutcomeKey.String(o))
	}
	return t, nil
}

// Bucket boundaries in seconds: a command takes milliseconds, a connection or
// a large message on a slow link minutes.
var durationBuckets = []float64{
	0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120, 300, 600,
}

// Bucket boundaries of transfer rates in bytes per second, from 8 KiB/s to 1 GiB/s.
var rateBuckets = []float64{
	8 << 10, 32 << 10, 128 << 10, 512 << 10, 1 << 20, 4 << 20, 16 << 20, 64 << 20, 256 << 20, 1 << 30,
}

// Bucket boundaries of recipients per message.
var rcptBuckets = []float64{1, 2, 5, 10, 20, 50, 100, 500, 1000}

// Bucket boundaries of message sizes in bytes, from 1 KiB to 64 MiB.
var sizeBuckets = []float64{
	1 << 10, 4 << 10, 16 << 10, 64 << 10, 256 << 10, 1 << 20, 4 << 20, 16 << 20, 64 << 20,
}

func (t *Telemetry) newInstruments(meter metric.Meter) error {
	var errs []error
	duration := func(name, desc string) metric.Float64Histogram {
		h, err := meter.Float64Histogram(name, metric.WithUnit("s"), metric.WithDescription(desc),
			metric.WithExplicitBucketBoundaries(durationBuckets...))
		errs = append(errs, err)
		return h
	}
	var err error

	t.activeConns, err = meter.Int64UpDownCounter("smtp.server.active_connections",
		metric.WithUnit("{connection}"), metric.WithDescription("Number of connections the server is serving."))
	errs = append(errs, err)
	t.connDuration = duration("smtp.server.connection.duration", "Duration of the connections of the server.")
	t.messageDuration = duration("smtp.server.message.duration",
		"Duration of receiving a message, including Session.Data.")
	t.messageSize, err = meter.Int64Histogram("smtp.server.message.size", metric.WithUnit("By"),
		metric.WithDescription("Size of the messages received."), metric.WithExplicitBucketBoundaries(sizeBuckets...))
	errs = append(errs, err)
	t.rejections, err = meter.Int64Counter("smtp.server.rejections", metric.WithUnit("{rejection}"),
		metric.WithDescription("Number of commands rejected with a negative reply."))
	errs = append(errs, err)
	t.dialDuration = duration("smtp.client.dial.duration", "Duration of connecting, up to the EHLO reply.")
	t.sendDuration = duration("smtp.client.send.duration", "Duration of sending a mail to a server.")
	t.recipients, err = meter.Int64Counter("smtp.client.recipients", metric.WithUnit("{recipient}"),
		metric.WithDescription("Number of recipients sent to, by outcome."))
	errs = append(errs, err)

	rate := func(name, desc string) metric.Float64Histogram {
		h, err := meter.Float64Histogram(name, metric.WithUnit("By/s"), metric.WithDescription(desc),
			metric.WithExplicitBucketBoundaries(rateBuckets...))
		errs = append(errs, err)
		return h
	}
	t.refused, err = meter.Int64Counter("smtp.server.connections.refused", metric.WithUnit("{connection}"),
		metric.WithDescription("Number of connections refused, by reason."))
	errs = append(errs, err)
	t.messageRcpts, err = meter.Int64Histogram("smtp.server.message.recipients", metric.WithUnit("{recipient}"),
		metric.WithDescription("Number of recipients of the messages received."),
		metric.WithExplicitBucketBoundaries(rcptBuckets...))
	errs = append(errs, err)
	t.messageTransfer = duration("smtp.server.message.transfer.duration",
		"Duration of receiving a message until its end was read.")
	t.messageRate = rate("smtp.server.message.transfer.rate",
		"Rate the messages of at least "+rateMinSizeText+" were received with.")
	t.clientConns, err = meter.Int64Counter("smtp.client.connections", metric.WithUnit("{connection}"),
		metric.WithDescription("Number of connections of the mailers, by how they are secured."))
	errs = append(errs, err)
	t.clientSize, err = meter.Int64Histogram("smtp.client.message.size", metric.WithUnit("By"),
		metric.WithDescription("Size of the messages sent."), metric.WithExplicitBucketBoundaries(sizeBuckets...))
	errs = append(errs, err)
	t.clientTransfer = duration("smtp.client.message.transfer.duration",
		"Duration of sending a message, from its first byte until the reply to it.")
	t.clientReply = duration("smtp.client.message.reply.duration",
		"Duration of waiting for the reply after writing a message, included in the transfer duration.")
	t.clientRate = rate("smtp.client.message.transfer.rate",
		"Rate the messages of at least "+rateMinSizeText+" were sent with, until the reply.")
	t.clientActive, err = meter.Int64UpDownCounter("smtp.client.active_connections",
		metric.WithUnit("{connection}"), metric.WithDescription("Number of connections the clients have open."))
	errs = append(errs, err)
	t.clientConnTime = duration("smtp.client.connection.duration",
		"Duration of the connections of the clients, from the EHLO reply until closed.")
	return errors.Join(errs...)
}

// errorOptions returns the options of a measurement failed with err, see ErrorType.
func (t *Telemetry) errorOptions(err error) []metric.RecordOption {
	return t.errorOpts[errorIndex(err)]
}

// started is the context returned by the Start methods: it carries the start
// time to the End methods, which get it back. A single allocation instead of
// a context value; 64 bytes, a size class: check unsafe.Sizeof when adding a field.
type started struct {
	context.Context // with the span

	span  trace.Span
	start time.Time
	rcpts int32 // MessageStart: the recipients of the message
	kind  kind
	owner uint16 // the id of the Telemetry that started it
}

// kind is the span a started context is for.
type kind uint8

const (
	kindSession kind = iota + 1 // ConnStart: smtp.session
	kindMessage                 // MessageStart: smtp.message
	kindDial                    // DialStart: smtp.dial
	kindSend                    // SendStart: smtp.send
)

// startedKey is the key a started context returns itself for, with the id of
// its Telemetry: a caller of the observer may pass a context derived from it
// (e.g. an observer wrapping Telemetry), the End methods still find it. Another
// Telemetry observing the same (e.g. both called by an observer fanning out)
// finds its own, not the one started last.
type startedKey uint16

// Value returns s for the startedKey of its Telemetry, otherwise the value of
// its parent.
func (s *started) Value(key any) any {
	if k, ok := key.(startedKey); ok && uint16(k) == s.owner {
		return s
	}
	return s.Context.Value(key)
}

// startedOf returns the started context of t ctx is or is derived from, nil
// if there is none. A started context of t is returned as it is, without a
// lookup.
func (t *Telemetry) startedOf(ctx context.Context) *started {
	if s, ok := ctx.(*started); ok && s.owner == t.id {
		return s
	}
	if s, ok := ctx.Value(t.key).(*started); ok {
		return s
	}
	return nil
}

// The options of the spans, as slices so starting a span doesn't allocate them.
var (
	serverSpan   = []trace.SpanStartOption{trace.WithSpanKind(trace.SpanKindServer)}
	clientSpan   = []trace.SpanStartOption{trace.WithSpanKind(trace.SpanKindClient)}
	internalSpan = []trace.SpanStartOption{trace.WithSpanKind(trace.SpanKindInternal)}
)

// start starts a span with opts and returns the context for it and the End method.
func (t *Telemetry) start(ctx context.Context, name string, k kind, opts []trace.SpanStartOption) *started {
	ctx, span := t.tracer.Start(ctx, name, opts...)
	return &started{Context: ctx, span: span, start: time.Now(), kind: k, owner: t.id}
}

// end returns the started context of kind k of ctx (see startedOf) and the
// seconds since it started. ok is false if there is none, a caller of the
// observer passed neither the returned context nor one derived from it (e.g.
// the context of the session to MessageEnd, it doesn't end smtp.session).
func (t *Telemetry) end(ctx context.Context, k kind) (s *started, seconds float64, ok bool) {
	if s = t.startedOf(ctx); s == nil || s.kind != k {
		return nil, 0, false
	}
	return s, time.Since(s.start).Seconds(), true
}

// startedKind returns the started context of t of kind k ctx is or is derived
// from, nil if there is none or the closest one is of another kind.
func (t *Telemetry) startedKind(ctx context.Context, k kind) *started {
	if s := t.startedOf(ctx); s != nil && s.kind == k {
		return s
	}
	return nil
}

// endSpan ends the span with err as its status.
func endSpan(span trace.Span, err error) {
	if err != nil && span.IsRecording() {
		span.SetStatus(codes.Error, statusDescription(err))
		span.SetAttributes(semconv.ErrorTypeKey.String(ErrorType(err)))
		if code := deltasmtp.StatusCode(err); code != 0 {
			span.SetAttributes(ReplyCodeKey.Int(code))
		}
	}
	span.End()
}

// statusDescription returns the description of the status of a span failed
// with err: the reply code and enhanced code of a rejection (e.g. "550 5.1.1"),
// otherwise its error.type (see ErrorType). Never the text of err: a reply, a
// command line or a failure of a recipient may contain addresses.
func statusDescription(err error) string {
	if st, ok := errors.AsType[*deltasmtp.StatusError](err); ok {
		desc := strconv.Itoa(st.Code)
		if enh := st.EnhancedCode.String(); enh != "" {
			desc += " " + enh
		}
		return desc
	}
	return ErrorType(err)
}

// replyCode returns code as value of the metric attribute smtp.reply.code: a
// reply code of RFC 5321 section 4.2 (2xx to 5xx, the second digit 0 to 5),
// 0 for any other. A remote server or a backend can't create more than 240
// time series.
func replyCode(code int) int {
	if code < 200 || code > 599 || code/10%10 > 5 {
		return 0
	}
	return code
}

// rate returns size per duration in bytes per second.
func rate(size int64, d time.Duration) float64 {
	return float64(size) / d.Seconds()
}
