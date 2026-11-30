package smtpwriter_test

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/uponusolutions/deltasmtp/internal/smtpreader"
	"github.com/uponusolutions/deltasmtp/internal/smtpwriter"
)

// encode dot-encodes msg written in the given pieces through a bufio.Writer of
// size bufSize.
func encode(t *testing.T, msg []byte, pieces []int, bufSize int) string {
	t.Helper()
	var wire bytes.Buffer
	d := smtpwriter.NewDot(bufio.NewWriterSize(&wire, bufSize))
	for _, k := range pieces {
		n, err := d.Write(msg[:k])
		require.NoError(t, err)
		require.Equal(t, k, n)
		msg = msg[k:]
	}
	require.NoError(t, d.Close())
	return wire.String()
}

// randomPieces splits n bytes at random.
func randomPieces(rng *rand.Rand, n int) []int {
	var pieces []int
	for n > 0 {
		k := 1 + rng.IntN(n)
		pieces = append(pieces, k)
		n -= k
	}
	return pieces
}

// checkEncoding requires the encoding of msg to be independent of how it is
// written (at once, byte by byte, at random) and of the buffer size, and to
// read back as the normalized message, ending exactly at its end of data line.
func checkEncoding(t *testing.T, rng *rand.Rand, msg []byte) {
	t.Helper()
	whole := encode(t, msg, []int{len(msg)}, 4096)
	bytewise := make([]int, len(msg))
	for i := range bytewise {
		bytewise[i] = 1
	}
	require.Equal(t, whole, encode(t, msg, bytewise, 16), "byte by byte: %q", msg)
	require.Equal(t, whole, encode(t, msg, randomPieces(rng, len(msg)), 16+rng.IntN(64)), "split: %q", msg)

	r := bufio.NewReader(strings.NewReader(whole + "NEXT"))
	got, err := io.ReadAll(smtpreader.NewDot(r, 0))
	require.NoError(t, err, "%q", msg)
	require.Equal(t, normalized(string(msg)), string(got), "%q", msg)
	rest, _ := io.ReadAll(r)
	require.Equal(t, "NEXT", string(rest), "%q", msg)
}

// Every byte value, long lines and small buffers: lines longer than the buffer
// take the line by line path, blocks of lines are cut at the buffer size.
func TestDotWriterProperties(t *testing.T) {
	rng := rand.New(rand.NewPCG(3, 4))
	random := rand.NewChaCha8([32]byte{3, 4})
	for range 3000 {
		msg := make([]byte, rng.IntN(400))
		_, _ = random.Read(msg) // every byte value
		for i := range msg {    // with many \r, \n and dots
			if c := rng.IntN(6); c < 3 {
				msg[i] = "\r\n."[c]
			}
		}
		checkEncoding(t, rng, msg)
	}
}

// Valid text, the common case: many \r\n lines, some starting with a dot,
// lines longer and shorter than the buffer.
func TestDotWriterTextProperties(t *testing.T) {
	rng := rand.New(rand.NewPCG(5, 6))
	for range 300 {
		var msg []byte
		for range rng.IntN(40) {
			if rng.IntN(4) == 0 {
				msg = append(msg, '.')
			}
			msg = append(msg, strings.Repeat("x", rng.IntN(100))...)
			msg = append(msg, '\r', '\n')
		}
		checkEncoding(t, rng, msg)
	}
}

func FuzzDotWriter(f *testing.F) {
	for _, seed := range []string{
		"", "a", ".a\r\n", "a\r\n.\r\nb", "a\r", "a\rb", "a\nb", "foo\r.\r\nMAIL FROM:<x>\r\n", "\r\r\n\n\r",
		strings.Repeat("y", 70) + "\r\n." + strings.Repeat("z", 30) + "\r\n",
	} {
		f.Add([]byte(seed), uint64(1))
	}
	f.Fuzz(func(t *testing.T, msg []byte, seed uint64) {
		checkEncoding(t, rand.New(rand.NewPCG(seed, 1)), msg)
	})
}

var errWrite = errors.New("write failed")

// failingWriter accepts n bytes, then fails.
type failingWriter struct{ n int }

func (w *failingWriter) Write(p []byte) (int, error) {
	if len(p) > w.n {
		n := w.n
		w.n = 0
		return n, errWrite
	}
	w.n -= len(p)
	return len(p), nil
}

// A failing connection is returned by Write and Close, in every state of the
// writer, and Write doesn't report more as written than it consumed.
func TestDotWriterWriteError(t *testing.T) {
	for _, tc := range []struct {
		name  string
		write string
	}{
		{"Lines", strings.Repeat("abc\r\n", 40)},
		{"DotLines", strings.Repeat(".a\r\n", 40)},
		{"Strays", strings.Repeat("a\nb\r", 40)},
		{"LongLine", strings.Repeat("x", 200) + "\r\n"},
		{"Unfinished", strings.Repeat("x", 200)},
	} {
		for allowed := range 40 {
			d := smtpwriter.NewDot(bufio.NewWriterSize(&failingWriter{allowed}, 16))
			n, err := d.Write([]byte(tc.write))
			if err == nil {
				err = d.Close()
			}
			require.ErrorIs(t, err, errWrite, "%s allowed %d", tc.name, allowed)
			require.LessOrEqual(t, n, len(tc.write))
		}
	}
	// Close after a \r held back, and after an unfinished line.
	for _, write := range []string{"a\r", "a", ""} {
		d := smtpwriter.NewDot(bufio.NewWriterSize(&failingWriter{0}, 16))
		_, err := d.Write([]byte(write))
		require.NoError(t, err) // buffered
		require.ErrorIs(t, d.Close(), errWrite, "%q", write)
	}
}

// Reset writes a new message, without the state of the last one.
func TestDotWriterReset(t *testing.T) {
	var wire bytes.Buffer
	var d smtpwriter.Dot
	d.Reset(bufio.NewWriter(&wire))
	_, _ = d.Write([]byte("first\r")) // a \r held back
	d.Reset(bufio.NewWriter(&wire))
	_, err := d.Write([]byte(".second\r\n"))
	require.NoError(t, err)
	require.NoError(t, d.Close())
	require.Equal(t, "..second\r\n.\r\n", wire.String())
}

// brokenWriter returns a bufio.Writer that already failed: bufio keeps the
// error, every further write returns it at once.
func brokenWriter(t *testing.T) *bufio.Writer {
	t.Helper()
	bw := bufio.NewWriterSize(&failingWriter{0}, 16)
	_, err := bw.Write(make([]byte, 17))
	require.ErrorIs(t, err, errWrite)
	return bw
}

// Every write of the writer returns the error of a broken connection, in every
// state: e.g. the \r\n completing a held back \r, a stray \r's space, a stuffed
// dot, and the end of an unfinished line and the end of data line in Close.
func TestDotWriterBrokenConnection(t *testing.T) {
	for _, tc := range []struct {
		name         string
		before, then string // written before (healthy) and after the connection broke
	}{
		{"CRLFCompletingHeldCR", "a\r", "\n"},
		{"SpaceForStrayHeldCR", "a\r", "b"},
		{"StuffedDot", "a\r\n", ".b"},
		{"Line", "", "a\r\n"},
		{"Stray", "", "a\nb"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := smtpwriter.NewDot(bufio.NewWriter(io.Discard))
			_, err := d.Write([]byte(tc.before))
			require.NoError(t, err)
			d.(*smtpwriter.Dot).W = brokenWriter(t)
			_, err = d.Write([]byte(tc.then))
			require.ErrorIs(t, err, errWrite)
		})
	}

	for _, before := range []string{"a\r", "a", "a\r\n"} { // held \r, unfinished line, complete
		d := smtpwriter.NewDot(bufio.NewWriter(io.Discard))
		_, err := d.Write([]byte(before))
		require.NoError(t, err)
		d.(*smtpwriter.Dot).W = brokenWriter(t)
		require.ErrorIs(t, d.Close(), errWrite, "%q", before)
	}
}
