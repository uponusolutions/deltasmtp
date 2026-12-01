package otelsmtp

import (
	"context"
	"crypto/tls"
	"math"
	"net"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/deltasmtp/server"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
	"go.opentelemetry.io/otel/trace"
)

// ConnStart starts the span smtp.session, see server.Observer.
func (t *Telemetry) ConnStart(ctx context.Context, c *server.Conn) context.Context {
	s := t.start(ctx, "smtp.session", kindSession, serverSpan)
	if s.span.IsRecording() {
		attrs := make([]attribute.KeyValue, 0, 3)
		if addr, ok := c.Conn().RemoteAddr().(*net.TCPAddr); ok {
			attrs = append(attrs,
				semconv.NetworkPeerAddress(addr.IP.String()), semconv.NetworkPeerPort(addr.Port))
		}
		_, implicit := c.Conn().(*tls.Conn) // the handshake follows
		s.span.SetAttributes(append(attrs, ImplicitTLSKey.Bool(implicit))...)
	}
	t.activeConns.Add(s, 1)
	return s
}

// ConnEnd ends the span smtp.session, see server.Observer.
func (t *Telemetry) ConnEnd(ctx context.Context, c *server.Conn, err error) {
	s, seconds, ok := t.end(ctx, kindSession)
	if !ok {
		return
	}
	t.activeConns.Add(s, -1)
	t.connDuration.Record(s, seconds, t.errorOptions(err)...)
	if s.span.IsRecording() {
		_, isTLS := c.TLSConnectionState()
		s.span.SetAttributes(
			HeloKey.String(truncate(c.Hostname(), maxHeloLength)), TLSKey.Bool(isTLS), AuthenticatedKey.Bool(c.Authenticated()))
	}
	endSpan(s.span, err)
}

// MessageStart starts the span smtp.message, see server.Observer.
func (t *Telemetry) MessageStart(ctx context.Context, _ *server.Conn, env *server.Envelope) context.Context {
	s := t.start(ctx, "smtp.message", kindMessage, internalSpan)
	s.rcpts = int32(min(len(env.Rcpts), math.MaxInt32))
	if s.span.IsRecording() {
		s.span.SetAttributes(RecipientCountKey.Int(len(env.Rcpts)))
	}
	return s
}

// MessageEnd ends the span smtp.message, see server.Observer.
func (t *Telemetry) MessageEnd(ctx context.Context, _ *server.Conn, size int64, transfer time.Duration, err error) {
	s, seconds, ok := t.end(ctx, kindMessage)
	if !ok {
		return
	}
	opts := t.errorOptions(err)
	t.messageDuration.Record(s, seconds, opts...)
	t.messageSize.Record(s, size, opts...)
	t.messageRcpts.Record(s, int64(s.rcpts), opts...)
	if transfer > 0 {
		t.messageTransfer.Record(s, transfer.Seconds(), opts...)
		if size >= RateMinSize {
			t.messageRate.Record(s, rate(size, transfer), opts...)
		}
	}
	if s.span.IsRecording() {
		s.span.SetAttributes(MessageSizeKey.Int64(size))
		if transfer > 0 {
			s.span.SetAttributes(TransferDurationKey.Float64(transfer.Seconds()),
				TransferRateKey.Float64(rate(size, transfer)))
		}
	}
	endSpan(s.span, err)
}

// ConnRefused counts the refused connection, see server.Observer.
func (t *Telemetry) ConnRefused(ctx context.Context, _ *server.Conn, err error) {
	t.refused.Add(ctx, 1, t.refusals[refusalIndex(err)]...)
}

// Rejected counts the rejection and adds it as event smtp.rejection to the
// span smtp.session, see server.Observer. ctx is the context of the session
// returned by the backend, it may have a span of its own: the event is added
// to smtp.session nevertheless if ctx is derived from the context of
// ConnStart, otherwise to the span of ctx.
func (t *Telemetry) Rejected(ctx context.Context, _ *server.Conn, cmd string, reply *deltasmtp.StatusError) {
	r := t.rejection(commandIndex(cmd), replyCode(reply.Code))
	t.rejections.Add(ctx, 1, r.opts...)
	span := trace.SpanFromContext(ctx)
	if s := t.startedKind(ctx, kindSession); s != nil {
		span = s.span
	}
	if span.IsRecording() {
		span.AddEvent("smtp.rejection", trace.WithAttributes(r.set.ToSlice()...))
	}
}

// maxHeloLength bounds smtp.helo: a domain has at most 255 octets (RFC 1035
// section 2.3.4), a client may send anything up to the line length.
const maxHeloLength = 255

// truncate returns s cut to at most n bytes, at the start of a rune.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// rejection is the attribute set of smtp.server.rejections and the event
// smtp.rejection for a command and reply code.
type rejection struct {
	set  attribute.Set
	opts []metric.AddOption
}

// rejectionCodes are the rejections of a command by the index of their reply
// code, see codeIndex: 121 pointers, 968 bytes in the size class of 1024.
type rejectionCodes [1 + 2*60]atomic.Pointer[rejection]

// rejectionOpts are the rejections by the index of their command (see
// commandIndex), created on first use: a rejection doesn't allocate its
// attribute set, but only the commands and codes used take memory.
type rejectionOpts [commandCount]atomic.Pointer[rejectionCodes]

// codeIndex returns the index of a code of replyCode in rejectionCodes: 0 for
// 0, 1 to 120 for 4xx and 5xx, -1 for a positive one (not cached).
func codeIndex(code int) int {
	switch {
	case code == 0:
		return 0
	case code < 400:
		return -1
	default:
		return 1 + (code/100-4)*60 + code/10%10*10 + code%10
	}
}

// rejection returns the rejection of the command of index cmd (see
// commandIndex) and the code of replyCode.
func (t *Telemetry) rejection(cmd, code int) *rejection {
	i := codeIndex(code)
	if i < 0 {
		return newRejection(cmd, code)
	}
	codes := t.rejected[cmd].Load()
	if codes == nil {
		codes = new(rejectionCodes)
		if !t.rejected[cmd].CompareAndSwap(nil, codes) {
			codes = t.rejected[cmd].Load()
		}
	}
	r := codes[i].Load()
	if r == nil {
		r = newRejection(cmd, code)
		if !codes[i].CompareAndSwap(nil, r) {
			r = codes[i].Load() // created concurrently, either is fine
		}
	}
	return r
}

func newRejection(cmd, code int) *rejection {
	set := attribute.NewSet(CommandKey.String(commandName(cmd)), ReplyCodeKey.Int(code))
	return &rejection{set: set, opts: []metric.AddOption{metric.WithAttributeSet(set)}}
}
