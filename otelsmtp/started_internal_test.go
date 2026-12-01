package otelsmtp

import (
	"context"
	"fmt"
	"testing"
	"unsafe"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/deltasmtp/server"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// started stays in the size class of 64 bytes.
func TestStartedSize(t *testing.T) {
	assert.Equal(t, uintptr(64), unsafe.Sizeof(started{}))
	assert.Equal(t, uintptr(968), unsafe.Sizeof(rejectionCodes{}), "in the size class of 1024 bytes")
}

func newTraced(t *testing.T) (*Telemetry, *tracetest.SpanRecorder) {
	t.Helper()
	spans := tracetest.NewSpanRecorder()
	tel, err := New(WithTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))))
	require.NoError(t, err)
	return tel, spans
}

// Two Telemetry called by one observer, each ending with the context of the
// other, end their own spans.
func TestStartedFanOut(t *testing.T) {
	a, spansA := newTraced(t)
	b, spansB := newTraced(t)

	ctx := context.Context(a.start(t.Context(), "a", kindSession, serverSpan))
	ctx = b.start(ctx, "b send", kindSend, clientSpan) // B's context of another kind in between
	ctx = b.start(ctx, "b", kindSession, serverSpan)
	ctx = context.WithValue(ctx, wrapperKey{}, 1) // derived by a wrapper

	sa := a.startedOf(ctx)
	sb := b.startedOf(ctx)
	require.NotNil(t, sa)
	require.NotNil(t, sb)
	assert.Equal(t, a.id, sa.owner)
	assert.Equal(t, b.id, sb.owner)
	assert.Equal(t, kindSession, sa.kind)
	assert.Equal(t, kindSession, sb.kind)

	// The fast path of the started context itself checks the owner too.
	assert.Same(t, sa, a.startedOf(sb))
	assert.Nil(t, b.startedOf(t.Context()))

	s, _, ok := a.end(ctx, kindSession)
	require.True(t, ok)
	assert.Same(t, sa, s)
	s.span.End()
	require.Len(t, spansA.Ended(), 1)
	assert.Empty(t, spansB.Ended())
}

func TestCodeIndex(t *testing.T) {
	seen := map[int]int{}
	for code := 400; code < 600; code++ {
		if replyCode(code) == 0 {
			continue
		}
		i := codeIndex(code)
		require.Positive(t, i, code)
		require.Less(t, i, len(rejectionCodes{}), code)
		if other, ok := seen[i]; ok {
			t.Fatalf("codes %d and %d share index %d", code, other, i)
		}
		seen[i] = code
	}
	assert.Len(t, seen, len(rejectionCodes{})-1)
	assert.Equal(t, 0, codeIndex(0))
	assert.Equal(t, -1, codeIndex(250))
}

// A rejection doesn't allocate once its attribute set exists, and has the
// bounded attributes.
func TestRejectionCached(t *testing.T) {
	tel, err := New()
	require.NoError(t, err)
	for _, c := range []struct {
		cmd  string
		code int
		want string
	}{
		{"RCPT", 550, "RCPT 550"},
		{"X-FOO", 421, "_OTHER 421"},
		{"", 421, " 421"},
		{"MAIL", 299, "MAIL 0"},
		{"MAIL", 250, "MAIL 250"}, // not cached
	} {
		r := tel.rejection(commandIndex(c.cmd), replyCode(c.code))
		cmd, _ := r.set.Value(CommandKey)
		code, _ := r.set.Value(ReplyCodeKey)
		assert.Equal(t, c.want, fmt.Sprint(cmd.AsString(), " ", code.AsInt64()))
		if c.code >= 400 {
			assert.Same(t, r, tel.rejection(commandIndex(c.cmd), replyCode(c.code)))
		}
	}

	reply := (*deltasmtp.StatusError)(deltasmtp.NewStatus(550, deltasmtp.EnhancedCode{5, 1, 1}, "no"))
	ctx := t.Context()
	tel.Rejected(ctx, nil, "RCPT", reply)
	allocs := testing.AllocsPerRun(100, func() { tel.Rejected(ctx, nil, "RCPT", reply) })
	assert.Zero(t, allocs)
}

func TestTruncate(t *testing.T) {
	assert.Equal(t, "abc", truncate("abc", 3))
	assert.Equal(t, "ab", truncate("abc", 2))
	assert.Equal(t, "a", truncate("aü", 2), "not within a rune")
	assert.Equal(t, "aü", truncate("aüb", 3))
}

func TestRefusalIndex(t *testing.T) {
	assert.Equal(t, refusalLimit, refusalIndex(fmt.Errorf("wrapped: %w", server.ErrConnectionLimit)))
	assert.Equal(t, refusalOther, refusalIndex(nil))
	assert.Equal(t, refusalOther, refusalIndex(uncomparable{}), "no map key, no panic")
}

type uncomparable []int

func (uncomparable) Error() string { return "uncomparable" }

type wrapperKey struct{}
