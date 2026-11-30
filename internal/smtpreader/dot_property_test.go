package smtpreader_test

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"math/rand/v2"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/deltasmtp/internal/smtpreader"
)

// decodeReference is a plain implementation of RFC 5321 section 4.5.2: the
// message ends at the first <CRLF>.<CRLF> (or a first line ".", the empty
// message), a dot starting a line is removed. rest is what follows the end of
// data line.
//
// ok is false without the end of data line: msg is then everything received,
// decoded, without an incomplete end of data line at the end ("." or ".\r" at
// the start of the last line, possibly the start of the end of data line).
func decodeReference(wire string) (msg, rest string, ok bool) {
	s := "\r\n" + wire // the first line starts after a virtual CRLF
	end := strings.Index(s, "\r\n.\r\n")
	if end < 0 {
		// An incomplete end of data line at the end isn't content.
		if strings.HasSuffix(s, "\r\n.") {
			s = s[:len(s)-1]
		} else if strings.HasSuffix(s, "\r\n.\r") {
			s = s[:len(s)-2]
		}
		return strings.ReplaceAll(s, "\r\n.", "\r\n")[2:], "", false
	}
	msg = strings.ReplaceAll(s[:end+2], "\r\n.", "\r\n")[2:]
	return msg, s[end+5:], true
}

// readAll reads the message from wire with the given buffer sizes, the rest of
// wire stays in the bufio.Reader.
func readAll(t *testing.T, wire string, chunk, readSize int) (msg string, br *bufio.Reader, err error) {
	t.Helper()
	br = bufio.NewReaderSize(fragmentReader{strings.NewReader(wire), chunk}, 16)
	r := smtpreader.NewDot(br, 0)
	var out bytes.Buffer
	buf := make([]byte, readSize)
	for {
		n, err := r.Read(buf)
		out.Write(buf[:n])
		if err != nil {
			if errors.Is(err, io.EOF) {
				err = nil
			}
			return out.String(), br, err
		}
	}
}

// checkAgainstReference requires the reader to decode wire like decodeReference,
// whatever the sizes of the input chunks and reads.
func checkAgainstReference(t *testing.T, wire string, chunk, readSize int) {
	t.Helper()
	got, br, err := readAll(t, wire, chunk, readSize)
	want, rest, ok := decodeReference(wire)
	if !ok {
		require.ErrorIs(t, err, io.ErrUnexpectedEOF, "%q", wire)
		require.Equal(t, want, got, "%q chunk %d read %d", wire, chunk, readSize)
		return
	}
	require.NoError(t, err, "%q", wire)
	require.Equal(t, want, got, "%q", wire)
	left, _ := io.ReadAll(br)
	require.Equal(t, rest, string(left), "read beyond the end of data: %q", wire)
}

// Only <CRLF>.<CRLF> ends the message: anything else is data, also with a bare
// CR or LF (SMTP smuggling), for random input split at random sizes.
func TestDotReaderMatchesReference(t *testing.T) {
	rng := rand.New(rand.NewPCG(7, 8))
	alphabet := []byte("\r\n\r\n..ab\x00\xff")
	for range 20000 {
		wire := make([]byte, rng.IntN(64))
		for i := range wire {
			wire[i] = alphabet[rng.IntN(len(alphabet))]
		}
		// Most random inputs have no end, append one now and then.
		if rng.IntN(2) == 0 {
			wire = append(wire, "\r\n.\r\nNEXT"...)
		}
		checkAgainstReference(t, string(wire), 1+rng.IntN(8), 1+rng.IntN(8))
	}
}

func FuzzDotReader(f *testing.F) {
	for _, seed := range []string{
		".\r\n", "a\r\n.\r\n", "..a\r\n.\r\nNEXT", "a\n.\nb\r\n.\r\n", "a\r.\r\nb\r\n.\r\n",
		"a\r\n.\nb\r\n.\r\n", "a\n.\r\nb\r\n.\r\n", "\r\n..\r\n.\r\n", "a\r\n.", "",
	} {
		f.Add(seed, 3, 5)
	}
	f.Fuzz(func(t *testing.T, wire string, chunk, readSize int) {
		checkAgainstReference(t, wire, 1+abs(chunk)%64, 1+abs(readSize)%64)
	})
}

func abs(i int) int {
	if i < 0 {
		return -i
	}
	return i
}

// The end of data variants a lenient receiver may accept (SMTP smuggling) are
// data here, only <CRLF>.<CRLF> ends the message.
func TestDotReaderSmugglingVariants(t *testing.T) {
	for _, variant := range []string{"\n.\n", "\n.\r\n", "\r\n.\n", "\r.\r\n", "\r\n.\r", "\r.\r", "\n.\r"} {
		wire := "a" + variant + "MAIL FROM:<evil@x>\r\n.\r\nNEXT"
		got, br, err := readAll(t, wire, 64, 64)
		require.NoError(t, err, "%q", variant)
		require.Contains(t, got, "MAIL FROM:<evil@x>", "the message ended early at %q", variant)
		left, _ := io.ReadAll(br)
		require.Equal(t, "NEXT", string(left))
	}
}

// Input ending before the end of data line fails with io.ErrUnexpectedEOF,
// after returning everything received, decoded, the same for every read size.
// Only an incomplete end of data line ("." or ".\r" starting the last line)
// isn't content, a stuffed line is.
func TestDotReaderShortInput(t *testing.T) {
	for _, tc := range []struct{ wire, want string }{
		{"", ""},
		{".", ""},
		{".\r", ""},
		{"\r", "\r"},
		{"\r\n", "\r\n"},
		{"a\r\n.\r", "a\r\n"},
		{"a\r\n.", "a\r\n"},
		{"..", "."},
		{".x", "x"},
		{"a\r\n..", "a\r\n."},
		{"a\r\n.x", "a\r\nx"},
		{"a\r\n.\rx", "a\r\n\rx"},
	} {
		for _, readSize := range []int{1, 2, 64} {
			got, _, err := readAll(t, tc.wire, 64, readSize)
			require.ErrorIs(t, err, io.ErrUnexpectedEOF, "%q", tc.wire)
			require.Equal(t, tc.want, got, "%q read %d", tc.wire, readSize)
		}
	}
}

// At EOF a \r\n is returned completely, even through a buffer one byte too
// short: the \r first, the \n with the next Read.
func TestDotReaderShortBufferAtEOF(t *testing.T) {
	r := smtpreader.NewDot(bufio.NewReader(strings.NewReader("ab\r\n.")), 0)
	b := make([]byte, 2)
	n, err := r.Read(b)
	require.NoError(t, err)
	require.Equal(t, "ab", string(b[:n]))

	n, err = r.Read(b[:1])
	require.NoError(t, err)
	require.Equal(t, "\r", string(b[:n]))

	rest, err := io.ReadAll(r)
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	require.Equal(t, "\n", string(rest))
}

// errReader returns its data and then err.
type errReader struct {
	data string
	err  error
}

func (r *errReader) Read(p []byte) (int, error) {
	if r.data == "" {
		return 0, r.err
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
}

// An error of the connection (e.g. a timeout) is sticky: every further Read
// returns it, Err reports it. The server relies on it to never accept a message
// the backend got only partly.
func TestDotReaderStickyError(t *testing.T) {
	r := smtpreader.NewDot(bufio.NewReader(&errReader{"partial\r\n", os.ErrDeadlineExceeded}), 0)
	got, err := io.ReadAll(r)
	require.ErrorIs(t, err, os.ErrDeadlineExceeded)
	require.Equal(t, "partial\r\n", string(got)) // the pending \r\n too, nothing follows
	for range 2 {
		n, err := r.Read(make([]byte, 8))
		require.Zero(t, n)
		require.ErrorIs(t, err, os.ErrDeadlineExceeded)
	}
	require.ErrorIs(t, r.(*smtpreader.Dot).Err(), os.ErrDeadlineExceeded)
}

// Err is nil after a complete message, io.EOF isn't an error.
func TestDotReaderErrNilAtEnd(t *testing.T) {
	r := smtpreader.NewDot(bufio.NewReader(strings.NewReader("a\r\n.\r\n")), 0)
	_, err := io.ReadAll(r)
	require.NoError(t, err)
	require.NoError(t, r.(*smtpreader.Dot).Err())
}

// Reset reads a new message, without the state or error of the last one.
func TestDotReaderReset(t *testing.T) {
	br := bufio.NewReader(strings.NewReader("toolong\r\n.\r\nok\r\n.\r\n"))
	var r smtpreader.Dot
	r.Reset(br, 3)
	_, err := io.ReadAll(&r)
	require.ErrorIs(t, err, deltasmtp.ErrDataTooLarge)

	_, _ = br.Discard(len("long\r\n.\r\n")) // the server closes the connection, here the rest is skipped
	r.Reset(br, 0)
	require.NoError(t, r.Err())
	got, err := io.ReadAll(&r)
	require.NoError(t, err)
	require.Equal(t, "ok\r\n", string(got))
}
