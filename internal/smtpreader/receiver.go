package smtpreader

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net/textproto"
	"slices"
	"strconv"
	"strings"

	"github.com/uponusolutions/deltasmtp"
)

// ErrTooManyResponseLines is returned if a response exceeds the maximum response lines.
var ErrTooManyResponseLines = textproto.ProtocolError("response has too many lines")

// Receiver reads command lines (server) or replies (client) from a connection.
type Receiver struct {
	*bufio.Reader
	maxLineLength      int
	maxResponseLines   int
	lineLengthExceeded bool
}

// NewReceiver returns a Receiver reading from conn. readerSize 0 uses 4 KiB, a
// zero or negative maxLineLength or maxResponseLines disables the limit.
func NewReceiver(
	conn io.Reader,
	readerSize int,
	maxLineLength int,
	maxResponseLines int,
) *Receiver {
	// No cmp.Or, it pushes NewReceiver over the inlining budget.
	if readerSize <= 0 {
		readerSize = 4096 // default
	}

	return &Receiver{
		Reader:             bufio.NewReaderSize(conn, readerSize),
		maxLineLength:      maxLineLength,
		maxResponseLines:   maxResponseLines,
		lineLengthExceeded: false,
	}
}

// Reset discards all state and switches to reading from conn, e.g. after a reconnect.
// It also clears an exceeded line length, which otherwise blocks all further reads.
func (t *Receiver) Reset(conn io.Reader) {
	t.Reader.Reset(conn)
	t.lineLengthExceeded = false
}

// ReadFullLine reads a single line from r,
// eliding the final \n or \r\n from the returned string.
func (t *Receiver) ReadFullLine() (string, error) {
	line, err := t.ReadFullLineBytes()
	return string(line), err
}

// ReadResponse reads a multi-line response of the form:
//
//	code-message line 1
//	code-message line 2
//	...
//	code message line n
//
// where code is a three-digit status code. Every line but the last has a
// hyphen after the code, the last one a space. Every line has the same code
// and enhanced code (RFC 5321 section 4.2.1), anything else is an error.
func (t *Receiver) ReadResponse() (*deltasmtp.Status, error) {
	line, err := t.ReadFullLine()
	if err != nil {
		return nil, err
	}
	status, continued, err := parseFirstCodeLine(line)
	if err != nil {
		return nil, err
	}

	if err = t.readResponseExtra(status, continued, true); err != nil {
		return nil, err
	}

	return status, nil
}

// ReadResponseValid returns an error if the code does not match expectation.
// An expected single line reply, the common case, is checked without allocating.
func (t *Receiver) ReadResponseValid(expectCode int) error {
	line, err := t.ReadFullLineBytes()
	if err != nil {
		return err
	}
	if code, ok := parseCode(line); ok && (len(line) == 3 || line[3] == ' ') && !IsCodeUnexpected(code, expectCode) {
		return nil
	}

	status, continued, err := parseFirstCodeLine(string(line))
	if err != nil {
		return err
	}

	unexpected := IsCodeUnexpected(status.Code, expectCode)

	err = t.readResponseExtra(status, continued, unexpected)
	if err != nil {
		return err
	}

	if unexpected {
		return status.Err()
	}

	return nil
}

func (t *Receiver) readResponseExtra(status *deltasmtp.Status, continued bool, appendMessage bool) error {
	if !continued {
		return nil
	}

	if appendMessage {
		// A reply usually arrives at once, the lines already buffered tell how
		// many to expect instead of growing the slice line by line.
		buffered, _ := t.Peek(t.Buffered())
		n := bytes.Count(buffered, []byte("\n"))
		if t.maxResponseLines > 0 {
			n = min(n, t.maxResponseLines)
		}
		status.Lines = slices.Grow(status.Lines, n)
	}

	codeString := strconv.Itoa(status.Code)
	enhCode := status.EnhancedCode.String()
	for lines := 1; continued; lines++ {
		if t.maxResponseLines > 0 && lines >= t.maxResponseLines {
			return ErrTooManyResponseLines
		}
		line, err := t.ReadFullLine()
		if err != nil {
			return err
		}
		var message string
		continued, message, err = parseExtraCodeLine(line, codeString, enhCode)
		if err != nil {
			return err
		}
		if appendMessage {
			status.Lines = append(status.Lines, message)
		}
	}
	return nil
}

// parseFirstCodeLine parses the first line of a reply (RFC 5321 section 4.2):
//
//	Reply-line = *( Reply-code "-" [ textstring ] CRLF )
//	             Reply-code [ SP textstring ] CRLF
func parseFirstCodeLine(line string) (*deltasmtp.Status, bool, error) {
	if len(line) < 3 || len(line) > 3 && line[3] != ' ' && line[3] != '-' {
		return nil, false, textproto.ProtocolError(fmt.Sprintf("short response: %q", line))
	}
	code, ok := parseCode(line)
	if !ok {
		return nil, false, textproto.ProtocolError(fmt.Sprintf("invalid response code: %q", line))
	}
	if len(line) == 3 { // only the code, the text is optional
		return deltasmtp.NewStatus(code, deltasmtp.EnhancedCode{}, ""), false, nil
	}
	continued := line[3] == '-'
	message := line[4:]

	// all 2xx, 4xx, and 5xx response lines may start with an enhanced code,
	// the text after it may be missing (e.g. "250 2.0.0")
	if code < 300 || code >= 400 {
		enhPart, rest, _ := strings.Cut(message, " ")
		if enhCode, ok := parseEnhancedCode(enhPart, code); ok {
			return deltasmtp.NewStatus(code, enhCode, rest), continued, nil
		}
	}
	return deltasmtp.NewStatus(code, deltasmtp.EnhancedCode{}, message), continued, nil
}

// parseExtraCodeLine parses a further line of a reply. It is strict like RFC 5321
// and RFC 2034: every line has the code and the enhanced code (if any) of the
// first line. The text is optional, also after the enhanced code (e.g. "250 2.0.0").
func parseExtraCodeLine(line string, codeString string, enhCode string) (bool, string, error) {
	rest, ok := strings.CutPrefix(line, codeString)
	if !ok {
		return false, "", textproto.ProtocolError(fmt.Sprintf("invalid response: %q", line))
	}
	if rest == "" { // the last line, only the code
		return false, "", nil
	}
	sep, text := rest[0], rest[1:]
	if sep != ' ' && sep != '-' {
		return false, "", textproto.ProtocolError(fmt.Sprintf("invalid response: %q", line))
	}
	if enhCode != "" {
		after, ok := strings.CutPrefix(text, enhCode)
		if !ok || after != "" && after[0] != ' ' {
			return false, "", textproto.ProtocolError(fmt.Sprintf("invalid response: %q", line))
		}
		text = strings.TrimPrefix(after, " ")
	}
	return sep == '-', text, nil
}

// parseEnhancedCode parses an enhanced status code (RFC 3463, RFC 2034):
//
//	status-code = class "." subject "." detail
//	class       = "2" / "4" / "5"   ; must match the first digit of the reply code
//	subject     = 1*3digit          ; without leading zeros
//	detail      = 1*3digit          ; without leading zeros
//
// Anything else isn't an enhanced code, but the start of the reply text, ok is
// false then. That is common (e.g. the greeting), so no error is built for it.
func parseEnhancedCode(s string, replyCode int) (code deltasmtp.EnhancedCode, ok bool) {
	if strings.Count(s, ".") != 2 {
		return deltasmtp.EnhancedCode{}, false
	}

	for i := range code {
		var part string
		part, s, _ = strings.Cut(s, ".")
		maxDigits := 3
		if i == 0 {
			maxDigits = 1
		}
		if len(part) == 0 || len(part) > maxDigits || len(part) > 1 && part[0] == '0' ||
			strings.IndexFunc(part, func(r rune) bool { return r < '0' || r > '9' }) != -1 {
			return deltasmtp.EnhancedCode{}, false
		}
		code[i], _ = strconv.Atoi(part)
	}

	if code[0] != replyCode/100 || code[0] != 2 && code[0] != 4 && code[0] != 5 {
		return deltasmtp.EnhancedCode{}, false
	}
	return code, true
}

// parseCode returns the reply code at the start of line, three digits from 100
// to 999. ok is false if line doesn't start with one.
func parseCode[T string | []byte](line T) (code int, ok bool) {
	if len(line) < 3 {
		return 0, false
	}
	for i := range 3 {
		c := line[i]
		if c < '0' || c > '9' || i == 0 && c == '0' {
			return 0, false
		}
		code = code*10 + int(c-'0')
	}
	return code, true
}

// IsCodeUnexpected reports whether code doesn't start with the digits of
// expectCode. For example, if expectCode is 31, every code outside [310,319] is
// unexpected. An expectCode of 0 accepts every code.
func IsCodeUnexpected(code int, expectCode int) bool {
	return 1 <= expectCode && expectCode < 10 && code/100 != expectCode ||
		10 <= expectCode && expectCode < 100 && code/10 != expectCode ||
		100 <= expectCode && expectCode < 1000 && code != expectCode
}

// ReadFullLineBytes is ReadFullLine without the conversion to a string. The
// returned bytes are only valid until the next read.
func (t *Receiver) ReadFullLineBytes() ([]byte, error) {
	// If the line limit was exceeded once, the connection shouldn't be used anymore.
	if t.lineLengthExceeded {
		return nil, deltasmtp.ErrTooLongLine
	}

	var line []byte
	for {
		l, more, err := t.ReadLine()
		if err != nil {
			return nil, err
		}

		if t.maxLineLength > 0 && len(l)+len(line) > t.maxLineLength {
			t.lineLengthExceeded = true
			return nil, deltasmtp.ErrTooLongLine
		}

		// Avoid the copy if the first call produced a full line.
		if line == nil && !more {
			return l, nil
		}
		line = append(line, l...)
		if !more {
			break
		}
	}
	return line, nil
}
