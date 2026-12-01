package otelsmtp

import (
	"context"
	"errors"
	"net"
	"strconv"
	"time"

	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/deltasmtp/client"
	"github.com/uponusolutions/deltasmtp/mailer"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
	"go.opentelemetry.io/otel/trace"
)

// DialStart starts the span smtp.dial, see client.Observer. It is of the
// client kind, unless it is a child of smtp.send (the client span then).
func (t *Telemetry) DialStart(ctx context.Context, addr string, implicitTLS bool) context.Context {
	opts := clientSpan
	if t.startedKind(ctx, kindSend) != nil {
		opts = internalSpan
	}
	s := t.start(ctx, "smtp.dial", kindDial, opts)
	if s.span.IsRecording() {
		s.span.SetAttributes(append(serverAttrs(addr), ImplicitTLSKey.Bool(implicitTLS))...)
	}
	return s
}

// serverAttrs returns the attributes server.address and server.port of addr.
func serverAttrs(addr string) []attribute.KeyValue {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return []attribute.KeyValue{semconv.ServerAddress(addr)}
	}
	attrs := []attribute.KeyValue{semconv.ServerAddress(host)}
	if p, err := strconv.Atoi(port); err == nil {
		attrs = append(attrs, semconv.ServerPort(p))
	}
	return attrs
}

// DialEnd ends the span smtp.dial, see client.Observer.
func (t *Telemetry) DialEnd(ctx context.Context, c *client.Client, err error) {
	s, seconds, ok := t.end(ctx, kindDial)
	if !ok {
		return
	}
	t.dialDuration.Record(s, seconds, t.errorOptions(err)...)
	if err == nil {
		t.clientActive.Add(s, 1) // until Closed
	}
	if s.span.IsRecording() {
		_, isTLS := c.TLSConnectionState()
		s.span.SetAttributes(TLSKey.Bool(isTLS))
		// The address connected to, with an internationalized host as A-labels
		// like server.address of smtp.send. DialStart had the caller's one.
		if addr := c.ServerAddress(); addr != "" {
			s.span.SetAttributes(serverAttrs(addr)...)
		}
	}
	endSpan(s.span, err)
}

// Closed counts the connection as closed and records how long it was open, see
// client.Observer. It has no context (the connection outlives the one of
// DialStart), there is no span of it.
func (t *Telemetry) Closed(_ *client.Client, connected time.Duration) {
	ctx := context.Background()
	t.clientActive.Add(ctx, -1)
	t.clientConnTime.Record(ctx, connected.Seconds())
}

// SendStart starts the span smtp.send, see mailer.Observer.
func (t *Telemetry) SendStart(ctx context.Context, _ *mailer.Mailer, _ string, rcpts []string) context.Context {
	s := t.start(ctx, "smtp.send", kindSend, clientSpan)
	if s.span.IsRecording() {
		s.span.SetAttributes(RecipientCountKey.Int(len(rcpts)))
	}
	return s
}

// SendEnd ends the span smtp.send and counts the recipients, see mailer.Observer.
func (t *Telemetry) SendEnd(ctx context.Context, m *mailer.Mailer, res mailer.Report, err error) {
	s, seconds, ok := t.end(ctx, kindSend)
	if !ok {
		return
	}
	t.sendDuration.Record(s, seconds, t.errorOptions(err)...)

	var accepted, temporary, permanent int64
	for _, r := range res.Responses {
		accepted += int64(len(r.Rcpts))
	}
	t.addRecipients(s, accepted, t.accepted)
	for _, f := range res.Failures {
		n := int64(len(f.Rcpts))
		if f.Temporary() {
			temporary += n
		} else {
			permanent += n
		}
		t.addFailed(s, n, f)
	}

	if s.span.IsRecording() {
		attrs := []attribute.KeyValue{
			AcceptedCountKey.Int64(accepted),
			TemporaryCountKey.Int64(temporary),
			PermanentCountKey.Int64(permanent),
		}
		if addr := m.ServerAddress(); addr != "" {
			attrs = append(attrs, serverAttrs(addr)...)
		}
		s.span.SetAttributes(attrs...)
		if err == nil && accepted == 0 && len(res.Failures) > 0 {
			// Not the error of the failures: it lists the recipients.
			s.span.SetStatus(codes.Error, "no recipient accepted")
		}
	}
	endSpan(s.span, err)
}

func (t *Telemetry) addRecipients(ctx context.Context, n int64, opts []metric.AddOption) {
	if n > 0 {
		t.recipients.Add(ctx, n, opts...)
	}
}

// addFailed counts the n recipients of the failure f, with the reply code if
// it is a rejection. Only failures build their attribute set.
func (t *Telemetry) addFailed(ctx context.Context, n int64, f deltasmtp.Failure) {
	outcome, opts := "permanent", t.permanent
	if f.Temporary() {
		outcome, opts = "temporary", t.temporary
	}
	if code := deltasmtp.StatusCode(f.Error); code != 0 {
		t.recipients.Add(ctx, n, metric.WithAttributeSet(attribute.NewSet(
			RecipientOutcomeKey.String(outcome), ReplyCodeKey.Int(replyCode(code)))))
		return
	}
	t.addRecipients(ctx, n, opts)
}

// Connected counts the connection by how it is secured and adds
// smtp.tls.outcome to the span smtp.send, see mailer.Observer. The span of a
// connection outside of a send (Mailer.Connect, a Verifier) belongs to the
// application or is another one of Telemetry (e.g. smtp.message of a backend
// connecting in Session.Data), it isn't changed.
func (t *Telemetry) Connected(ctx context.Context, m *mailer.Mailer, fallback error) {
	outcome := outcomePlain
	switch _, isTLS := m.Client().TLSConnectionState(); {
	case isTLS:
		outcome = outcomeTLS
	case errors.Is(fallback, mailer.ErrNoSTARTTLS):
		outcome = outcomeNoSTARTTLS
	case fallback != nil:
		outcome = outcomeSTARTTLSFailed
	default: // plain as configured
	}
	t.clientConns.Add(ctx, 1, t.outcomes[outcome]...)
	if s := t.startedKind(ctx, kindSend); s != nil && s.span.IsRecording() {
		s.span.SetAttributes(TLSOutcomeKey.String(outcome))
		if fallback != nil {
			s.span.AddEvent("smtp.tls.fallback", trace.WithAttributes(fallbackAttrs(outcome, fallback)...))
		}
	}
}

// fallbackAttrs returns the attributes of the event smtp.tls.fallback: the
// outcome, and why STARTTLS failed (error.type, smtp.reply.code of a
// rejection). Not the text of the error, a reply may contain addresses.
func fallbackAttrs(outcome string, fallback error) []attribute.KeyValue {
	attrs := []attribute.KeyValue{TLSOutcomeKey.String(outcome)}
	if outcome == outcomeNoSTARTTLS {
		return attrs // not an error, the server doesn't offer it
	}
	attrs = append(attrs, semconv.ErrorTypeKey.String(ErrorType(fallback)))
	if code := deltasmtp.StatusCode(fallback); code != 0 {
		attrs = append(attrs, ReplyCodeKey.Int(code))
	}
	return attrs
}

// Transferred records the size, durations and rate of a message sent and adds
// the event smtp.transfer to the span smtp.send, see mailer.Observer.
func (t *Telemetry) Transferred(ctx context.Context, _ *mailer.Mailer, size int64, transfer, reply time.Duration,
	err error,
) {
	opts := t.errorOptions(err)
	total := transfer + reply
	t.clientSize.Record(ctx, size, opts...)
	t.clientTransfer.Record(ctx, total.Seconds(), opts...)
	t.clientReply.Record(ctx, reply.Seconds(), opts...)
	if size >= RateMinSize && total > 0 {
		t.clientRate.Record(ctx, rate(size, total), opts...)
	}
	if s := t.startedKind(ctx, kindSend); s != nil && s.span.IsRecording() {
		attrs := []attribute.KeyValue{
			MessageSizeKey.Int64(size),
			TransferDurationKey.Float64(total.Seconds()),
			ReplyDurationKey.Float64(reply.Seconds()),
		}
		if total > 0 {
			attrs = append(attrs, TransferRateKey.Float64(rate(size, total)))
		}
		if err != nil {
			attrs = append(attrs, semconv.ErrorTypeKey.String(ErrorType(err)))
		}
		s.span.AddEvent("smtp.transfer", trace.WithAttributes(attrs...))
	}
}
