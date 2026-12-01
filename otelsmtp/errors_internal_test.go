package otelsmtp

import (
	"fmt"
	"io"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/uponusolutions/deltasmtp"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
)

// Every error.type has its precomputed options: a missing one would record a
// failure without attributes, like a success.
func TestErrorOptions(t *testing.T) {
	tel, err := New()
	require.NoError(t, err)
	for i, errorType := range errorTypes {
		require.Len(t, tel.errorOpts[i], 1, errorType)
	}
	_ = semconv.ErrorTypeKey
}

func TestReplyCode(t *testing.T) {
	for code, want := range map[int]int{
		0: 0, 199: 0, 200: 200, 250: 250, 354: 354, 421: 421, 550: 550, 559: 559, 599: 0, 560: 0, 600: 0, 999: 0, -1: 0,
	} {
		assert.Equal(t, want, replyCode(code), code)
	}
}

func TestStatusDescription(t *testing.T) {
	assert.Equal(t, "550 5.1.1", statusDescription(
		deltasmtp.NewStatus(550, deltasmtp.EnhancedCode{5, 1, 1}, "<a@b.c>: no such user").Err()))
	assert.Equal(t, "421", statusDescription(deltasmtp.NewStatus(421, deltasmtp.EnhancedCode{}, "bye").Err()))
	assert.Equal(t, "connection_closed", statusDescription(fmt.Errorf("rcpt <a@b.c>: %w", io.EOF)))
}
