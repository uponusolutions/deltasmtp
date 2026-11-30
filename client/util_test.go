package client

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestEncodeXtext(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"plain@example.com", "plain@example.com"},
		{"e=mc2@example.com", "e+3Dmc2@example.com"},
		{"a+b c", "a+2Bb+20c"},
		{"ä@example.com", "+C3+A4@example.com"}, // every octet, not the code point
		{"€", "+E2+82+AC"},
	} {
		require.Equal(t, tc.want, encodeXtext(tc.in), tc.in)
	}
}

// RFC 6533 EmbeddedUnicodeChar: '\' is escaped, a code point has at least two
// hex digits. The server's decoder accepts every result (see
// TestDecodeUTF8AddrXtextClientForms in the server).
func TestEncodeUTF8Addr(t *testing.T) {
	for _, tc := range []struct{ in, unitext, xtext string }{
		{"plain@example.com", "plain@example.com", "plain@example.com"},
		{"e=mc2@example.com", `e\x{3D}mc2@example.com`, `e\x{3D}mc2@example.com`},
		{`a\b@example.com`, `a\x{5C}b@example.com`, `a\x{5C}b@example.com`},
		{"a+b c", `a\x{2B}b\x{20}c`, `a\x{2B}b\x{20}c`},
		{"a\tb", `a\x{09}b`, `a\x{09}b`},
		{"ä@example.com", "ä@example.com", `\x{E4}@example.com`},
		{"€😀", "€😀", `\x{20AC}\x{1F600}`},
	} {
		require.Equal(t, tc.unitext, encodeUTF8AddrUnitext(tc.in), tc.in)
		require.Equal(t, tc.xtext, encodeUTF8AddrXtext(tc.in), tc.in)
	}
}

// Paths longer than RFC 5321 section 4.5.3.1 allows are refused before they
// are sent, the server would reject them with 501 Path too long.
func TestValidatePath(t *testing.T) {
	domain := func(n int) string { return strings.Repeat("d", n-len(".org")) + ".org" }
	for _, ok := range []string{
		"", // the null reverse-path
		strings.Repeat("l", 64) + "@example.org",
		`"` + strings.Repeat("l", 61) + ` "@example.org`, // 64 octets with the quotes
		"l@" + domain(252), // 254 octets
	} {
		require.NoError(t, validatePath(ok), ok)
	}
	for _, long := range []string{
		strings.Repeat("l", 65) + "@example.org",
		`"` + strings.Repeat("l", 62) + ` "@example.org`,
		"l@" + domain(253),
		"a\r@example.org", // CR, see validateLine
	} {
		require.ErrorIs(t, validatePath(long), ErrRefused, long)
	}
}

// A path can't end early in the command line, e.g. to add a parameter.
func TestValidatePathChars(t *testing.T) {
	for _, ok := range []string{
		"bob@example.org",
		`"bob smith"@example.org`,
		`"a\"b>c"@example.org`, // quoted-pair and '>' in a quoted local-part
		"jörg@example.org",     // UTF-8, left to the server (SMTPUTF8)
		"bob@[192.0.2.1]",
	} {
		require.NoError(t, validatePath(ok), ok)
	}
	for _, bad := range []string{
		"a@b> NOTIFY=NEVER",
		"x> RET=FULL",
		"<bob@example.org>",
		"bob smith@example.org",
		"bob\t@example.org",
		"bob\x00@example.org",
		`"bob@example.org`,          // unterminated quote
		`"bo` + "\x01" + `b"@x.org`, // control character in a quoted local-part
		`"bob"@x.org> SIZE=1`,
	} {
		require.ErrorIs(t, validatePath(bad), ErrRefused, bad)
	}
}
