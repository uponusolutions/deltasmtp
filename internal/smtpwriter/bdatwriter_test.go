package smtpwriter_test

import (
	"bufio"
	"bytes"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/uponusolutions/deltasmtp/internal/smtpwriter"
)

func TestBdatWriterWithoutSize(t *testing.T) {
	t.Run("TwoWrites", func(t *testing.T) {
		var buf bytes.Buffer
		d := smtpwriter.NewBdat(bufio.NewWriter(&buf), func() error { return nil }, 0)
		writeChunks(t, d, "a", "b")
		require.NoError(t, d.Close())
		require.Equal(t, "BDAT 1\r\naBDAT 1\r\nbBDAT 0 LAST\r\n", buf.String())
	})

	// An empty write sends nothing, "BDAT 0" without LAST is invalid.
	t.Run("EmptyWrite", func(t *testing.T) {
		var buf bytes.Buffer
		d := smtpwriter.NewBdat(bufio.NewWriter(&buf), func() error { return nil }, 0)
		writeChunks(t, d, "a", "", "b")
		require.NoError(t, d.Close())
		require.Equal(t, "BDAT 1\r\naBDAT 1\r\nbBDAT 0 LAST\r\n", buf.String())
	})

	t.Run("WithError", func(t *testing.T) {
		var buf bytes.Buffer
		d := smtpwriter.NewBdat(bufio.NewWriter(&buf), func() error { return errors.New("failed") }, 0)
		n, err := d.Write([]byte("ab"))
		require.Equal(t, 2, n)
		require.ErrorContains(t, err, "failed")
	})
}

func TestBdatWriterError(t *testing.T) {
	t.Run("ErrorTooMuch", func(t *testing.T) {
		var buf bytes.Buffer
		d := smtpwriter.NewBdat(bufio.NewWriter(&buf), func() error { return nil }, 1)
		writeChunks(t, d, "a")
		_, err := d.Write([]byte("b"))
		require.ErrorIs(t, err, smtpwriter.ErrSize)
	})

	// A short message isn't padded, it is an error.
	t.Run("ErrorTooLess", func(t *testing.T) {
		var buf bytes.Buffer
		w := bufio.NewWriter(&buf)
		d := smtpwriter.NewBdat(w, func() error { return nil }, 3)
		writeChunks(t, d, "a", "b")
		require.ErrorIs(t, d.Close(), smtpwriter.ErrSize)
		require.NoError(t, w.Flush())
		require.Equal(t, "BDAT 3 LAST\r\nab", buf.String())
	})

	// RFC 3030 section 2: no BDAT after a rejected chunk, the rejection is
	// returned by every further Write and by Close.
	t.Run("NothingAfterRejection", func(t *testing.T) {
		var buf bytes.Buffer
		errRejected := errors.New("554 rejected")
		d := smtpwriter.NewBdat(bufio.NewWriter(&buf), func() error { return errRejected }, 0)
		_, err := d.Write([]byte("a"))
		require.ErrorIs(t, err, errRejected)
		_, err = d.Write([]byte("b"))
		require.ErrorIs(t, err, errRejected)
		require.ErrorIs(t, d.Close(), errRejected)
		require.Equal(t, "BDAT 1\r\na", buf.String())
	})
}

func TestBdatWriterWithSize(t *testing.T) {
	t.Run("TwoWrites", func(t *testing.T) {
		var buf bytes.Buffer
		d := smtpwriter.NewBdat(bufio.NewWriter(&buf), func() error { return nil }, 2)
		writeChunks(t, d, "a", "b")
		require.NoError(t, d.Close())
		require.Equal(t, "BDAT 2 LAST\r\nab", buf.String())
	})

	t.Run("ManyWrites", func(t *testing.T) {
		var buf bytes.Buffer
		d := smtpwriter.NewBdat(bufio.NewWriter(&buf), func() error { return nil }, 7)
		writeChunks(t, d, "ab", "cd", "ef", "g")
		require.NoError(t, d.Close())
		require.Equal(t, "BDAT 7 LAST\r\nabcdefg", buf.String())
	})
}
