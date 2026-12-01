package client

import (
	"strconv"
	"strings"

	"github.com/uponusolutions/deltasmtp/internal/idn"
	"github.com/uponusolutions/deltasmtp/internal/parse"
)

// validateLine checks to see if a line has CR or LF.
func validateLine(line string) error {
	if strings.ContainsAny(line, "\n\r") {
		return refusedError("smtp: a line must not contain CR or LF")
	}
	return nil
}

// validatePath refuses a mailbox the server rejects with 501 Path too long (RFC
// 5321 section 4.5.3.1): a local-part over 64 octets or a path over 256, the
// angle brackets included. It is measured as given, a quoted local-part with
// its quotes.
//
// It also refuses what would end the path in the command line: angle brackets,
// a space or a control character outside a quoted local-part. Otherwise e.g.
// "a@b> NOTIFY=NEVER" would add a parameter to the command.
func validatePath(mailbox string) error {
	if err := validateLine(mailbox); err != nil {
		return err
	}
	if err := validatePathChars(mailbox); err != nil {
		return err
	}
	local, _, found := strings.CutLast(mailbox, "@")
	if !found {
		local = mailbox
	}
	if len(local) > 64 || len(mailbox) > 256-len("<>") {
		return refusedError("smtp: path too long (RFC 5321 section 4.5.3.1)")
	}
	return nil
}

// validatePathChars refuses a mailbox with a control character, an
// unterminated quoted local-part, or '<', '>' or a space outside of it: they
// end the path. Other characters are left to the server, e.g. UTF-8 with SMTPUTF8.
func validatePathChars(mailbox string) error {
	quoted, escaped := false, false
	for i := range len(mailbox) {
		switch ch := mailbox[i]; {
		case ch < ' ' || ch == 0x7f:
			return refusedError("smtp: a path must not contain control characters")
		case escaped:
			escaped = false
		case quoted && ch == '\\': // quoted-pair
			escaped = true
		case ch == '"' && (i == 0 || quoted): // quoted local-part (RFC 5321 section 4.1.2)
			quoted = !quoted
		case !quoted && (ch == ' ' || ch == '<' || ch == '>'):
			return refusedError("smtp: a path must not contain angle brackets or spaces")
		default:
		}
	}
	if quoted {
		return refusedError("smtp: unterminated quoted local-part")
	}
	return nil
}

// encodeXtext encodes raw string to the xtext form in RFC 3461. xtext escapes
// octets, a non-ASCII character is escaped byte by byte ("ä" is "+C3+A4").
func encodeXtext(raw string) string {
	var out strings.Builder
	out.Grow(len(raw))
	for i := range len(raw) {
		ch := raw[i]
		if ch >= '!' && ch <= '~' && ch != '+' && ch != '=' {
			out.WriteByte(ch)
			continue
		}
		out.WriteByte('+')
		out.WriteByte(upperHex[ch>>4])
		out.WriteByte(upperHex[ch&0xF])
	}
	return out.String()
}

const upperHex = "0123456789ABCDEF"

// encodeUTF8AddrUnitext encodes raw string to the utf-8-addr-unitext form in RFC 6533.
func encodeUTF8AddrUnitext(raw string) string {
	return encodeText(raw, false)
}

// encodeUTF8AddrXtext encodes raw string to the utf-8-addr-xtext form in RFC 6533.
func encodeUTF8AddrXtext(raw string) string {
	return encodeText(raw, true)
}

// encodeText keeps printable non-space US-ASCII except '+', '=' and '\', and
// non-ASCII characters unless escapeNonASCII is set. Every other character is
// escaped as EmbeddedUnicodeChar of RFC 6533: "\x{" and its code point in
// upper case hex with at least two digits (HEXPOINT), e.g. "\x{3D}" for '='.
func encodeText(raw string, escapeNonASCII bool) string {
	var out strings.Builder
	out.Grow(len(raw))

	for _, ch := range raw {
		printable := ch >= '!' && ch <= '~' && ch != '+' && ch != '=' && ch != '\\'
		if printable || ch > '\x7F' && !escapeNonASCII {
			out.WriteRune(ch)
			continue
		}
		out.WriteString(`\x{`)
		hex := strconv.FormatInt(int64(ch), 16)
		if len(hex) < 2 {
			out.WriteByte('0')
		}
		out.WriteString(strings.ToUpper(hex))
		out.WriteByte('}')
	}
	return out.String()
}

// limit returns a numeric limit advertised by the LIMITS extension (RFC 9422).
//
// RFC 9422 section 3.7: if the LIMITS parameters are syntactically invalid,
// they are ignored entirely; if only the value of a limit is invalid, only that
// limit is ignored. Numeric limits are 1 to 999999 without leading zeros.
func limit(ext map[string]string, name string) (int, bool) {
	param, ok := ext["LIMITS"]
	if !ok {
		return 0, false
	}

	var value string
	found := false
	// limits-param = limit-name-value 0*[SP limit-name-value]
	for nv := range strings.SplitSeq(param, " ") {
		n, v, hasValue := strings.Cut(nv, "=")
		if !validLimitName(n) || (hasValue && !validLimitValue(v)) {
			return 0, false
		}
		if !found && strings.EqualFold(n, name) {
			value, found = v, true
		}
	}

	if !found || len(value) < 1 || len(value) > 6 || value[0] < '1' || value[0] > '9' {
		return 0, false
	}
	n, err := strconv.Atoi(value)
	if err != nil {
		return 0, false
	}
	return n, true
}

// validLimitName checks limit-name = 1*(ALPHA / DIGIT / "-" / "_").
func validLimitName(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		alpha := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'
		digit := r >= '0' && r <= '9'
		if !alpha && !digit && r != '-' && r != '_' {
			return false
		}
	}
	return true
}

// validLimitValue checks limit-value = 1*(%x21-3A / %x3C-7E), any VCHAR except ";".
func validLimitValue(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < 0x21 || s[i] > 0x7e || s[i] == ';' {
			return false
		}
	}
	return true
}

// asciiMailbox returns mailbox with its domain as A-labels unless the command
// uses SMTPUTF8 (smtputf8): RFC 5321 only allows ASCII domains without it, also
// if the server supports it (RFC 6531 section 3.2). An ASCII mailbox is
// returned at once.
func asciiMailbox(mailbox string, smtputf8 bool) (string, error) {
	if smtputf8 || parse.IsASCII(mailbox) {
		return mailbox, nil
	}
	ascii, err := idn.Mailbox(mailbox)
	if err != nil {
		return "", refusedError("smtp: " + err.Error())
	}
	return ascii, nil
}
