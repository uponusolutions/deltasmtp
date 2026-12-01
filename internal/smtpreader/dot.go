package smtpreader

import (
	"bufio"
	"bytes"
	"errors"
	"io"

	"github.com/uponusolutions/deltasmtp"
)

// Dot reads a dot-encoded message (RFC 5321 section 4.5.2) up to the end of
// data line. The zero value is unusable, it is set up by NewDot or Reset.
type Dot struct {
	r     *bufio.Reader
	state int
	limit int64 // Maximum bytes of the message, 0 for no limit.
	read  int64 // Bytes of the message returned by Read, see Received.
	err   error // sticky, see Err
}

// NewDot creates a new dot reader.
func NewDot(reader *bufio.Reader, maxMessageBytes int64) io.Reader {
	dr := &Dot{}
	dr.Reset(reader, maxMessageBytes)
	return dr
}

// Reset sets r up to read a new message like a Dot of NewDot. It lets a
// connection reuse its reader for every message.
func (r *Dot) Reset(reader *bufio.Reader, maxMessageBytes int64) {
	*r = Dot{r: reader, limit: max(maxMessageBytes, 0)}
}

// crlfdot starts a line with a leading dot, possibly the end of data line.
var crlfdot = []byte("\r\n.")

const (
	stateBegin = iota // Initial state, beginning of first line.
	stateLine         // Somewhere inside a line.
	stateCR           // Wrote \r.
	stateEOF          // Reached .\r\n end marker line.
)

// Read reads in some more bytes.
// Run data through a simple state machine to
// elide leading dots and detect End-of-Data
// (<CR><LF>.<CR><LF>) line.
//
//nolint:revive // cognitive-complexity: a single state machine loop keeps the hot path fast.
func (r *Dot) Read(b []byte) (int, error) {
	if r.state == stateEOF {
		return 0, io.EOF
	}
	if r.err != nil {
		return 0, r.err
	}
	if len(b) == 0 {
		// io.Reader allows reading nothing, the states below write to b[0].
		return 0, nil
	}

	if r.limit > 0 {
		remaining := r.limit - r.read
		if remaining <= 0 {
			r.err = deltasmtp.ErrDataTooLarge // sticky, see Err
			return 0, r.err
		}

		if int64(len(b)) > remaining {
			b = b[0:remaining]
		}
	}

	var n int       // Data written to b.
	var skipped int // How many.

	c, err := r.peek(len(b))

	// To reach this state it is necessary that 5 bytes are still in the buffer ready to be consumed.
	// So there shouldn't be a case where err happens and there aren't 5 bytes in c at this point.
	switch r.state {
	case stateCR:
		// write \n
		b[0] = '\n'
		n++
		skipped += 2
		if len(c) >= 5 && c[3] == '\r' && c[4] == '\n' {
			r.state = stateEOF
			skipped += 2 // skip \r\n of the end of data line
			return r.finalize(n, skipped, err)
		}
		r.state = stateLine
		if err != nil && incompleteEnd(c[3:]) {
			skipped += len(c) - 3
			return r.finalize(n, skipped, err)
		}
		b = b[1:]
		c = c[3:]
	case stateBegin:
		// nothing to do
		if len(c) == 0 {
			return r.finalize(n, skipped, err)
		}

		if c[0] == '.' {
			// need to check .\r\n
			if len(c) < 3 && (err == nil || incompleteEnd(c[1:])) {
				return r.finalize(n, skipped, err)
			}

			// already finish, empty data
			if len(c) >= 3 && c[1] == '\r' && c[2] == '\n' {
				skipped += 3
				r.state = stateEOF
				return r.finalize(n, skipped, err)
			}

			skipped++
			c = c[1:]
		}
		r.state = stateLine
	default:
	}

	for {
		i := bytes.Index(c, crlfdot)

		// No full \r\n. found.
		if i == -1 {
			l := len(c)

			if l > 1 && c[l-2] == '\r' && c[l-1] == '\n' && err == nil {
				// Ends with \r\n, write everything before.
				n += copy(b, c[:l-2])
			} else if l > 0 && c[l-1] == '\r' && err == nil {
				// Ends with \r, write everything before.
				n += copy(b, c[:l-1])
			} else {
				n += copy(b, c)
			}

			break
		}

		// i is \r, \n.\r\n needs to be accessible. Not at the end of the
		// input with a stuffed line: decoded below.
		if len(c)-1 < i+4 && (err == nil || incompleteEnd(c[i+3:])) {
			if err != nil {
				n += copy(b, c[:i+2])
				if len(b) >= len(c[:i+2]) {
					skipped = len(c) - (i + 2)
				} else if len(b) == len(c[:i+2])-1 {
					r.state = stateCR // Next time we want to write '\n'.
					skipped--         // Prevent \r from being discarded
				}
			} else if i > 0 {
				// Not enough bytes to check for \r\n.\r\n,
				// write everything before
				n += copy(b, c[:i])
			}

			break
		}

		p := copy(b, c[:i+2])
		n += p

		// b was too small
		if p < i+2 {
			// we only wrote \r
			if i+2-p == 1 {
				r.state = stateCR // Next time we want to write '\n'.
				skipped--         // Prevent \r from being discarded
			}
			break
		}

		// The end of data line \r\n.\r\n
		if i+4 < len(c) && c[i+3] == '\r' && c[i+4] == '\n' {
			r.state = stateEOF
			skipped += 3 // skip .\r\n
			break
		}

		skipped++ // . isn't written
		b = b[i+2:]
		c = c[i+3:]
	}

	return r.finalize(n, skipped, err)
}

// incompleteEnd reports whether rest, what the input ended with after a dot
// starting a line, may be the start of the end of data line ".\r\n": nothing or
// "\r". It isn't content then, otherwise the dot is a stuffed one.
func incompleteEnd(rest []byte) bool {
	return len(rest) == 0 || len(rest) == 1 && rest[0] == '\r'
}

func (r *Dot) finalize(n int, skipped int, err error) (int, error) {
	// n + skipped is never more than what was peeked,
	// so it is guaranteed to work
	_, _ = r.r.Discard(n + skipped)

	r.read += int64(n)

	// as long as something was written, we do not propagate the err if any
	if n > 0 {
		return n, nil
	}

	if errors.Is(err, io.EOF) && r.state != stateEOF {
		err = io.ErrUnexpectedEOF
	} else if err == nil && r.state == stateEOF {
		err = io.EOF
	}
	if err != nil && err != io.EOF { //nolint:errorlint // set above, unwrapped
		r.err = err
	}

	return n, err
}

// Received returns the bytes of the message read so far, without the dot
// stuffing and the end of data line.
func (r *Dot) Received() int64 {
	return r.read
}

// Err returns the sticky error of Read, nil if there was none (io.EOF isn't an
// error). After an error every Read returns it again: the rest of the message
// can't be read, a backend that ignored it can't have the message accepted.
func (r *Dot) Err() error {
	return r.err
}

func (r *Dot) peek(blen int) ([]byte, error) {
	minimumPeek := 5
	if r.state == stateBegin {
		minimumPeek = 3
	}

	// IMPORTANT: We cannot wait on read,
	// because no EOL returns. So we call peek with minimumPeek to fill the buffer probably with more
	// to get as much data as possible in the second peek.
	if r.r.Buffered() < minimumPeek {
		_, _ = r.r.Peek(minimumPeek)
	}
	// min 5, max buffer size, default len(b)
	return r.r.Peek(max(min(blen, r.r.Buffered()), minimumPeek))
}
