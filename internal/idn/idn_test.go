package idn

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestToASCII(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"example.com", "example.com"},
		{"Example.COM", "Example.COM"}, // ASCII is returned unchanged
		{"bücher.de", "xn--bcher-kva.de"},
		{"BÜCHER.de", "xn--bcher-kva.de"}, // mapped to lower case
		{"straße.de", "xn--strae-oqa.de"}, // IDNA2008, not transitional ("strasse")
		{"bücher.de.", "xn--bcher-kva.de."},
		{"[192.0.2.1]", "[192.0.2.1]"},
	} {
		got, err := ToASCII(tc.in)
		require.NoError(t, err, tc.in)
		require.Equal(t, tc.want, got, tc.in)
	}

	_, err := ToASCII("ü-.de") // a label must not end with a hyphen
	require.ErrorIs(t, err, ErrInvalid)
}

func TestMailbox(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"bob@example.com", "bob@example.com"},
		{"bob@bücher.de", "bob@xn--bcher-kva.de"},
		{"jörg@bücher.de", "jörg@xn--bcher-kva.de"}, // the local part has no ASCII form
		{"jörg@example.com", "jörg@example.com"},
		{`"a@b"@bücher.de`, `"a@b"@xn--bcher-kva.de`}, // the domain follows the last '@'
		{"bücher", "bücher"},                          // no domain
		{"", ""},
	} {
		got, err := Mailbox(tc.in)
		require.NoError(t, err, tc.in)
		require.Equal(t, tc.want, got, tc.in)
	}

	_, err := Mailbox("bob@ü-.de")
	require.ErrorIs(t, err, ErrInvalid)
}

func TestHostPort(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"mail.example.com:25", "mail.example.com:25"},
		{"mail.bücher.de:25", "mail.xn--bcher-kva.de:25"},
		{"[::1]:25", "[::1]:25"},
		{"bücher", "bücher"}, // no port, left to the dialer
	} {
		got, err := HostPort(tc.in)
		require.NoError(t, err, tc.in)
		require.Equal(t, tc.want, got, tc.in)
	}

	_, err := HostPort("ü-.de:25")
	require.ErrorIs(t, err, ErrInvalid)
}

// ASCII names, nearly all, cost nothing.
func TestASCIINoAllocs(t *testing.T) {
	allocs := testing.AllocsPerRun(100, func() {
		_, _ = ToASCII("example.com")
		_, _ = Mailbox("bob@example.com")
		_, _ = Mailbox("jörg@example.com")
		_, _ = HostPort("mail.example.com:25")
	})
	require.Zero(t, allocs)
}
