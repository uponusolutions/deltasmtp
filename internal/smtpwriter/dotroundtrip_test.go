package smtpwriter_test

import (
	"bufio"
	"bytes"
	"io"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/uponusolutions/deltasmtp/internal/smtpreader"
	"github.com/uponusolutions/deltasmtp/internal/smtpwriter"
)

// normalized is what a dot-encoded message reads back as: a stray \r or \n,
// not part of a \r\n, is a space, and the message ends with a line end.
func normalized(s string) string {
	lines := strings.Split(s, "\r\n")
	for i, line := range lines {
		lines[i] = strings.NewReplacer("\r", " ", "\n", " ").Replace(line)
	}
	s = strings.Join(lines, "\r\n")
	if !strings.HasSuffix(s, "\r\n") {
		s += "\r\n"
	}
	return s
}

// Whatever is written, split however, the reader gets exactly the normalized
// message and the end of data line isn't found early (no smuggling).
func TestDotWriterReaderRoundTrip(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	alphabet := []byte("\r\n\r\n.abcdefgh")
	for range 20000 {
		msg := make([]byte, rng.IntN(300))
		for i := range msg {
			msg[i] = alphabet[rng.IntN(len(alphabet))]
		}

		var wire bytes.Buffer
		d := smtpwriter.NewDot(bufio.NewWriter(&wire))
		for rest := msg; len(rest) > 0; {
			k := 1 + rng.IntN(len(rest))
			_, err := d.Write(rest[:k])
			require.NoError(t, err)
			rest = rest[k:]
		}
		require.NoError(t, d.Close())

		wire.WriteString("NEXT") // must stay unread
		r := bufio.NewReader(&wire)
		got, err := io.ReadAll(smtpreader.NewDot(r, 0))
		require.NoError(t, err, "%q", msg)
		require.Equal(t, normalized(string(msg)), string(got), "%q", msg)
		rest, _ := io.ReadAll(r)
		require.Equal(t, "NEXT", string(rest), "%q", msg)
	}
}
