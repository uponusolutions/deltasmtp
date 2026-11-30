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

	for _, in := range []string{"+", "+A", "a+4", "+4g", "+3d", "+GG", "a=b", "a\x01b", "ä", "a\x7fb", "+2B\x00"} {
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

// Malformed forms of RFC 6533: raw specials and HEXPOINTs outside their range
// (leading zeros, surrogates, beyond U+10FFFF).
func TestDecodeUTF8AddrXtextInvalid(t *testing.T) {
	for _, in := range []string{
		"a b", "a+b", "a=b", `a\b`, "a\x01b", // raw specials and controls
		`\x{0}`, `\x{41}`, `\x{0A}`, `\x{0FF}`, `\x{0100}`, `\x{D800}`, `\x{0FFFF}`,
		`\x{01FFFF}`, `\x{110000}`, `\x{1234567}`,
	} {
		_, err := decodeUTF8AddrXtext(in)
		require.Error(t, err, in)
	}
}

func TestDecodeTypedAddress(t *testing.T) {
	for _, tc := range []struct{ in, typ, addr string }{
		{"rfc822;a+2Bb@example.com", "RFC822", "a+b@example.com"},
		{"utf-8;\\x{E4}@example.com", "UTF-8", "ä@example.com"},
	} {
		typ, addr, err := decodeTypedAddress(tc.in)
		require.NoError(t, err, tc.in)
		require.Equal(t, tc.typ, string(typ), tc.in)
		require.Equal(t, tc.addr, addr, tc.in)
	}

	for _, in := range []string{"", "rfc822", ";a@b", "rfc822;", "x400;a@b", "rfc822;+C3+A4@b", "utf-8;a b"} {
		_, _, err := decodeTypedAddress(in)
		require.Error(t, err, in)
	}
}

func TestDecodeSASLResponse(t *testing.T) {
	b, err := decodeSASLResponse("=")
	require.NoError(t, err)
	require.Empty(t, b)

	b, err = decodeSASLResponse("YQ==")
	require.NoError(t, err)
	require.Equal(t, []byte("a"), b)

	_, err = decodeSASLResponse("*")
	require.Error(t, err)
}
