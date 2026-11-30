package parse

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/uponusolutions/deltasmtp"
)

func TestParser(t *testing.T) {
	validReversePaths := []struct {
		raw, path, after string
	}{
		{"<>", "", ""},
		{"<> SIZE=10", "", "SIZE=10"},
		{"<root@nsa.gov>", "root@nsa.gov", ""},
		{"root@nsa.gov", "root@nsa.gov", ""},
		{"<root@nsa.gov> AUTH=asdf@example.org", "root@nsa.gov", "AUTH=asdf@example.org"},
		{"root@nsa.gov AUTH=asdf@example.org", "root@nsa.gov", "AUTH=asdf@example.org"},
	}
	for _, tc := range validReversePaths {
		p := Parser{tc.raw}
		path, err := p.ReversePath()
		if assert.NoError(t, err, tc.raw) {
			assert.Equal(t, tc.path, path, tc.raw)
			assert.Equal(t, tc.after, p.S, tc.raw)
		}
	}

	invalidReversePaths := []string{
		"",
		" ",
		"asdf",
		"<>x",
		"<Foo Bar <root@nsa.gov>>",
		" BODY=8BITMIME SIZE=12345",
		"a:b:c@example.org",
		"<root@nsa.gov",
	}
	for _, tc := range invalidReversePaths {
		p := Parser{tc}
		_, err := p.ReversePath()
		assert.Error(t, err, tc)
	}
}

func TestParserPath(t *testing.T) {
	valid := []struct {
		raw, path, after string
	}{
		// dot-string
		{"<user@example.org>", "user@example.org", ""},
		{"<first.last@example.org>", "first.last@example.org", ""},
		{"<a!#$%&'*+-/=?^_`{|}~z@example.org>", "a!#$%&'*+-/=?^_`{|}~z@example.org", ""},
		{"<user@sub-1.example.org> NOTIFY=NEVER", "user@sub-1.example.org", "NOTIFY=NEVER"},
		// quoted-string whose content is a dot-string is unquoted
		{`<"user"@example.org>`, "user@example.org", ""},
		{`<"first.last"@example.org>`, "first.last@example.org", ""},
		{`<"us\er"@example.org>`, "user@example.org", ""},
		// quoted-string that needs quoting stays quoted
		{`<"x> NOTIFY=NEVER ORCPT=rfc822;y"@example.org>`, `"x> NOTIFY=NEVER ORCPT=rfc822;y"@example.org`, ""},
		{`<"user@internal"@example.org>`, `"user@internal"@example.org`, ""},
		{`<"a b"@example.org>`, `"a b"@example.org`, ""},
		{`<"a\"b"@example.org>`, `"a\"b"@example.org`, ""},
		{`<"a\\b"@example.org>`, `"a\\b"@example.org`, ""},
		{`<"a\ b"@example.org>`, `"a b"@example.org`, ""},
		{`<"a..b"@example.org>`, `"a..b"@example.org`, ""},
		{`<""@example.org>`, `""@example.org`, ""},
		// source route is discarded
		{"<@a.example,@b.example:user@example.org>", "user@example.org", ""},
		{"<@a.example:user@example.org>", "user@example.org", ""},
		// address literals
		{"<user@[192.0.2.1]>", "user@[192.0.2.1]", ""},
		{"<user@[IPv6:2001:db8::1]>", "user@[IPv6:2001:db8::1]", ""},
		{"<user@[x-tag:some-content]>", "user@[x-tag:some-content]", ""},
		// SMTPUTF8 (RFC 6531)
		{"<jösé@bücher.example>", "jösé@bücher.example", ""},
		{`<"jö sé"@example.org>`, `"jö sé"@example.org`, ""},
	}
	for _, tc := range valid {
		p := Parser{tc.raw}
		path, err := p.Path()
		if assert.NoError(t, err, tc.raw) {
			assert.Equal(t, tc.path, path, tc.raw)
			assert.Equal(t, tc.after, p.S, tc.raw)
		}
	}

	invalid := []string{
		"<>",
		"<user>",
		"<@example.org>",
		"<user@>",
		"<a@b@c>",
		"a@b@c",
		"<user@example.org>x",
		"user@example.org>",
		"<user@example.org",
		// dot-string
		"<.user@example.org>",
		"<user.@example.org>",
		"<a..b@example.org>",
		"<a b@example.org>",
		"<a\"b@example.org>",
		"<a\\b@example.org>",
		"<a(b)@example.org>",
		"<a,b@example.org>",
		"<a;b@example.org>",
		"<a:b@example.org>",
		"<a[b]@example.org>",
		// quoted-string
		`<"user@example.org>`,
		`<"a"b"@example.org>`,
		"<\"a\tb\"@example.org>",
		"<\"a\x00b\"@example.org>",
		"<\"a\\\x00\"@example.org>",
		"<\"\xff\"@example.org>",
		// domain
		"<user@-example.org>",
		"<user@example-.org>",
		"<user@example..org>",
		"<user@.example.org>",
		"<user@example.org.>",
		"<user@exa_mple.org>",
		"<user@example.org;x>",
		"<user@\xffexample.org>",
		// address literal
		"<user@[192.0.2.1>",
		"<user@[]>",
		"<user@[192.0.2]>",
		"<user@[192.0.2.256]>",
		"<user@[IPv6:192.0.2.1]>",
		"<user@[IPv6:fe80::1%eth0]>",
		"<user@[IPv6:zz::1]>",
		"<user@[-tag:x]>",
		"<user@[tag:]>",
		"<user@[tag:a b]>",
		"<user@[192.0.2.1]x>",
		// source route
		"<@:user@example.org>",
		"<@a.example user@example.org>",
		"<@a.example,b.example:user@example.org>",
		"@a.example:user@example.org",
	}
	for _, tc := range invalid {
		p := Parser{tc}
		_, err := p.Path()
		assert.Error(t, err, tc)
	}
}

func TestParserMailbox(t *testing.T) {
	for _, tc := range []struct{ raw, mbox, after string }{
		{"user@example.org", "user@example.org", ""},
		{`"a b"@example.org`, `"a b"@example.org`, ""},
		{"user@example.org>", "user@example.org", ">"},
	} {
		p := Parser{tc.raw}
		mbox, err := p.Mailbox()
		if assert.NoError(t, err, tc.raw) {
			assert.Equal(t, tc.mbox, mbox, tc.raw)
			assert.Equal(t, tc.after, p.S, tc.raw)
		}
	}
}

func TestIsASCII(t *testing.T) {
	for s, want := range map[string]bool{
		"":                 true,
		"user@example.org": true,
		"\x00\x7f":         true,
		"jösé@example.org": false,
		"user@bücher.de":   false,
		"\x80":             false,
	} {
		assert.Equal(t, want, IsASCII(s), s)
	}
}

// RFC 5321 section 4.1.1.3: RCPT accepts the reserved "<Postmaster>" without
// domain, any other forward-path like Path.
func TestParserForwardPath(t *testing.T) {
	for _, tc := range []struct{ raw, path, after string }{
		{"<Postmaster>", "Postmaster", ""},
		{"<postmaster>", "Postmaster", ""},
		{"<POSTMASTER> NOTIFY=NEVER", "Postmaster", "NOTIFY=NEVER"},
		{"<postmaster@example.org>", "postmaster@example.org", ""},
		{"<user@example.org>", "user@example.org", ""},
	} {
		p := Parser{S: tc.raw}
		path, err := p.ForwardPath()
		require.NoError(t, err, tc.raw)
		require.Equal(t, tc.path, path, tc.raw)
		require.Equal(t, tc.after, p.S, tc.raw)
	}

	for _, raw := range []string{"<Postmasters>", "<Postmaster>x", "Postmaster", "<user>"} {
		p := Parser{S: raw}
		_, err := p.ForwardPath()
		require.Error(t, err, raw)
	}
}

func TestCmd(t *testing.T) {
	valid := []struct {
		line, cmd, arg string
	}{
		{"", "", ""},
		{"noop", "NOOP", ""},
		{"NOOP\r\n", "NOOP", ""},
		{"MAIL FROM:<a@b>", "MAIL", "FROM:<a@b>"},
		{"rcpt  TO:<a@b> ", "RCPT", "TO:<a@b>"},
		{"STARTTLS", "STARTTLS", ""},
		{"starttls", "STARTTLS", ""},
		// arguments are returned, the server rejects them (RFC 3207)
		{"STARTTLS x", "STARTTLS", "x"},
	}
	for _, tc := range valid {
		cmd, arg, err := Cmd(tc.line)
		if assert.NoError(t, err, tc.line) {
			assert.Equal(t, tc.cmd, cmd, tc.line)
			assert.Equal(t, tc.arg, arg, tc.line)
		}
	}

	for _, line := range []string{"NO", "NOOPS", "STARTTLSX", "MAILFROM:<a@b>", "STARTTLS\tx"} {
		_, _, err := Cmd(line)
		assert.Error(t, err, line)
	}
}

func TestArgs(t *testing.T) {
	var buf [8]Arg
	args, err := Args(buf[:0], "body=8BITMIME SIZE=1024 SMTPUTF8")
	require.NoError(t, err)
	assert.Equal(t, []Arg{{"BODY", "8BITMIME"}, {"SIZE", "1024"}, {"SMTPUTF8", ""}}, args)

	args, err = Args(buf[:0], "")
	require.NoError(t, err)
	assert.Empty(t, args)

	for _, s := range []string{"SIZE=1  BODY=7BIT", " SIZE=1", "SIZE=1 ", "A=b=c"} {
		_, err := Args(buf[:0], s)
		assert.Error(t, err, s)
	}
}

func TestCheckNotifySet(t *testing.T) {
	valid := [][]deltasmtp.DSNNotify{
		{deltasmtp.DSNNotifyNever},
		{deltasmtp.DSNNotifySuccess, deltasmtp.DSNNotifyFailure, deltasmtp.DSNNotifyDelayed},
	}
	for _, v := range valid {
		assert.NoError(t, CheckNotifySet(v), v)
	}

	invalid := [][]deltasmtp.DSNNotify{
		nil,
		{"ALWAYS"},
		{deltasmtp.DSNNotifySuccess, deltasmtp.DSNNotifySuccess},
		{deltasmtp.DSNNotifyNever, deltasmtp.DSNNotifyFailure},
	}
	for _, v := range invalid {
		assert.Error(t, CheckNotifySet(v), v)
	}
}

// Every parameter may be given once, keys are compared case-insensitively.
func TestArgsDuplicate(t *testing.T) {
	var buf [8]Arg
	for _, s := range []string{"SIZE=1 SIZE=2", "SMTPUTF8 smtputf8", "BODY=7BIT SIZE=1 body=8BITMIME"} {
		_, err := Args(buf[:0], s)
		require.Error(t, err, s)
	}

	// Only the args of s are checked, not the ones already in the slice.
	args, err := Args([]Arg{{Key: "SIZE"}}, "SIZE=1")
	require.NoError(t, err)
	assert.Len(t, args, 2)
}

// The limits of RFC 5321 section 4.5.3.1: 64 octets for the local-part, 256
// for the path (254 for the mailbox without angle brackets).
func TestMailboxLength(t *testing.T) {
	// domain of n octets, labels of at most 63 octets
	domain := func(n int) string {
		var d []string
		for n > 0 {
			l := min(n, 63)
			if n-l == 1 { // no empty label after the dot
				l--
			}
			d = append(d, strings.Repeat("d", l))
			n -= l + 1
		}
		return strings.Join(d, ".")
	}

	longest := strings.Repeat("l", 64) + "@" + domain(254-65)
	require.Len(t, longest, 254)
	for _, mbox := range []string{
		strings.Repeat("l", 64) + "@example.org",
		longest,
		"<" + longest + ">",
		`"` + strings.Repeat("l", 61) + ` "@example.org`, // 64 octets with the quotes
	} {
		p := Parser{mbox}
		_, err := p.Path()
		require.NoError(t, err, mbox)
	}

	for _, mbox := range []string{
		strings.Repeat("l", 65) + "@example.org",
		`"` + strings.Repeat("l", 62) + ` "@example.org`,
		"a" + longest,
		"<l@" + domain(253) + ">",
	} {
		p := Parser{mbox}
		_, err := p.Path()
		require.ErrorIs(t, err, deltasmtp.ErrPathTooLong, mbox)
	}
}
