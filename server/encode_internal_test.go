package server

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDecodeXtext(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"plain@example.com", "plain@example.com"},
		{"e+3Dmc2@example.com", "e=mc2@example.com"},
		{"a+2Bb", "a+b"},
		{"+C3+A4@example.com", "ä@example.com"}, // octets above 0x7F
		{"+FF", "\xff"},
	} {
		got, err := decodeXtext(tc.in)
		require.NoError(t, err, tc.in)
		require.Equal(t, tc.want, got, tc.in)
	}

	for _, in := range []string{"+", "+A", "a+4", "+4g", "+3d", "+GG"} {
		_, err := decodeXtext(in)
		require.Error(t, err, in)
	}
}

// The forms the client encodes (TestEncodeUTF8Addr in the client) decode to
// the original address.
func TestDecodeUTF8AddrXtextClientForms(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{`e\x{3D}mc2@example.com`, "e=mc2@example.com"},
		{`a\x{5C}b@example.com`, `a\b@example.com`},
		{`a\x{2B}b\x{20}c`, "a+b c"},
		{`a\x{09}b`, "a\tb"},
		{"ä@example.com", "ä@example.com"},
		{`\x{E4}@example.com`, "ä@example.com"},
		{`\x{20AC}\x{1F600}`, "€😀"},
	} {
		got, err := decodeUTF8AddrXtext(tc.in)
		require.NoError(t, err, tc.in)
		require.Equal(t, tc.want, got, tc.in)
	}
}
