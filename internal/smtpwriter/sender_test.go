package smtpwriter

import (
	"io"
	"testing"

	"github.com/stretchr/testify/require"
)

// A zero or negative size uses the default of 4 KiB.
func TestNewSenderDefaultSize(t *testing.T) {
	for _, size := range []int{0, -1} {
		require.Equal(t, 4096, NewSender(io.Discard, size).Size(), size)
	}
	require.Equal(t, 100, NewSender(io.Discard, 100).Size())
}
