package client

import (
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
