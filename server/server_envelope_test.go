package server_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/deltasmtp/server"
)

func TestServerMailParams(t *testing.T) {
	smtputf8 := server.WithEnableSMTPUTF8(true)
	const noSMTPUTF8 = "555 5.5.4 SMTPUTF8 is not implemented"
	tests := []struct {
		name string
		opts []server.Option
		cmd  string
		want string // reply prefix
	}{
		{name: "empty", cmd: "MAIL FROM:", want: "501 5.5.2 "},
		{name: "null sender", cmd: "MAIL FROM:<>", want: "250 "},
		{name: "smtputf8", opts: []server.Option{smtputf8}, cmd: "MAIL FROM:<alice@wonderland.book> SMTPUTF8", want: "250 "},
		{name: "smtputf8 disabled", cmd: "MAIL FROM:<alice@wonderland.book> SMTPUTF8", want: noSMTPUTF8},
		{name: "vrfy smtputf8 disabled", cmd: "VRFY alice@wonderland.book SMTPUTF8", want: noSMTPUTF8},
		{
			name: "smtputf8 value", opts: []server.Option{smtputf8},
			cmd: "MAIL FROM:<alice@wonderland.book> SMTPUTF8=x", want: "501 5.5.4 SMTPUTF8 takes no value",
		},
		{
			name: "vrfy smtputf8 value", opts: []server.Option{smtputf8},
			cmd: "VRFY alice@wonderland.book SMTPUTF8=x", want: "501 5.5.4 SMTPUTF8 takes no value",
		},
		{
			name: "requiretls value", opts: []server.Option{server.WithEnableREQUIRETLS(true)},
			cmd: "MAIL FROM:<alice@wonderland.book> REQUIRETLS=x", want: "501 5.5.4 REQUIRETLS takes no value",
		},
		{
			name: "xoorg not xtext", opts: []server.Option{server.WithEnableXOORG(true)},
			cmd: "MAIL FROM:<alice@wonderland.book> XOORG=a\x01b", want: "501 5.5.4 Malformed XOORG",
		},
		{name: "8bitmime", cmd: "MAIL FROM:<alice@wonderland.book> BODY=8bitMIME", want: "250 "},
		{name: "unknown body", cmd: "MAIL FROM:<alice@wonderland.book> BODY=RABIIT", want: "501 5.5.4 "},
		{name: "unknown param", cmd: "MAIL FROM:<alice@wonderland.book> RABIIT", want: "555 5.5.4 "},
		// RFC 5321 4.1.1.11: an unimplemented parameter is 555, before its value is checked.
		{
			name: "xoorg disabled malformed",
			cmd:  "MAIL FROM:<alice@wonderland.book> XOORG=",
			want: "555 5.5.4 XOORG is not implemented",
		},
		{name: "invalid size", cmd: "MAIL FROM:<alice@wonderland.book> SIZE=rabbit", want: "501 5.5.4 "},
		{
			name: "size too large",
			opts: []server.Option{server.WithMaxMessageBytes(4294967294)},
			cmd:  "MAIL FROM:<alice@wonderland.book> SIZE=4294967295",
			want: "552 5.3.4 ",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, c, scanner := testServerAuthenticated(t, nil, tt.opts...)
			expect(t, c, scanner, tt.cmd, tt.want)
		})
	}
}

func TestServerEmptyTo(t *testing.T) {
	_, _, c, scanner := testServerAuthenticated(t, nil)

	expect(t, c, scanner, "MAIL FROM:<root@nsa.gov>", "250 ")
	expect(t, c, scanner, "RCPT TO:", "501 5.5.2 ")
}

func TestServerSMTPUTF8_NonASCIIAddress(t *testing.T) {
	be, _, c, scanner := testServerAuthenticated(t, nil, server.WithEnableSMTPUTF8(true))

	// Without SMTPUTF8 non-ASCII addresses are rejected.
	expect(t, c, scanner, "MAIL FROM:<jösé@example.org>", "550 5.6.7 ")
	expect(t, c, scanner, "VRFY <jösé@example.org>", "550 5.6.8 ")
	expect(t, c, scanner, "MAIL FROM:<alice@example.org>", "250 ")
	expect(t, c, scanner, "RCPT TO:<jösé@example.org>", "553 5.6.7 ")
	expect(t, c, scanner, "RCPT TO:<bob@bücher.example>", "553 5.6.7 ")
	expect(t, c, scanner, "RSET", "250 ")

	// With SMTPUTF8 they are accepted.
	expect(t, c, scanner, "VRFY <jösé@example.org> SMTPUTF8", "252 ")
	expect(t, c, scanner, "MAIL FROM:<jösé@example.org> SMTPUTF8", "250 ")
	expect(t, c, scanner, "RCPT TO:<bob@bücher.example>", "250 ")
	expect(t, c, scanner, "DATA", "354 ")
	expect(t, c, scanner, "Hey\r\n.", "250 ")
	require.Len(t, be.messages, 1)
	require.Equal(t, "jösé@example.org", be.messages[0].From)
	require.Equal(t, []string{"bob@bücher.example"}, be.messages[0].To)

	// The SMTPUTF8 parameter only applies to its own transaction.
	expect(t, c, scanner, "MAIL FROM:<alice@example.org>", "250 ")
	expect(t, c, scanner, "RCPT TO:<bob@bücher.example>", "553 5.6.7 ")
}

func TestServerQuotedAddress(t *testing.T) {
	be, _, c, scanner := testServerAuthenticated(t, nil)

	expect(t, c, scanner, "MAIL FROM:<\"root\"@nsa.gov>", "250 ")
	expect(t, c, scanner, `RCPT TO:<"x> NOTIFY=NEVER ORCPT=rfc822;y"@example.org>`, "250 ")
	expect(t, c, scanner, `RCPT TO:<"user@internal"@example.org>`, "250 ")
	for _, rcpt := range []string{"<a@b@c>", "a@b@c", "<a..b@example.org>", "<a@example.org>x"} {
		expect(t, c, scanner, "RCPT TO:"+rcpt, "501 5.5.2 ")
	}
	expect(t, c, scanner, "DATA", "354 ")
	expect(t, c, scanner, "Hey\r\n.", "250 ")

	require.Len(t, be.messages, 1)
	msg := be.messages[0]
	require.Equal(t, "root@nsa.gov", msg.From)
	require.Equal(t, []string{`"x> NOTIFY=NEVER ORCPT=rfc822;y"@example.org`, `"user@internal"@example.org`}, msg.To)
	// The quoted local-part must not be parsed as RCPT parameters.
	require.Nil(t, msg.RcptOpts[0].Notify)
	require.Empty(t, msg.RcptOpts[0].OriginalRecipient)
}

func TestServer_recipientNecessary(t *testing.T) {
	be, _, c, scanner, _ := testServerEhlo(t, nil)

	send(t, c, scanner, "MAIL FROM: root@nsa.gov")
	expect(t, c, scanner, "DATA", "554 5.5.1 ") // no valid recipients

	send(t, c, scanner, "RCPT TO:<root@gchq.gov.uk>")
	send(t, c, scanner, "DATA")
	expect(t, c, scanner, "Hey <3\r\n.", "250 ")

	require.Empty(t, be.messages)
	require.Len(t, be.anonmsgs, 1)
}

func TestServer_authParam_invalidHexchar(t *testing.T) {
	_, _, c, scanner, _ := testServerEhlo(t, nil)

	// Invalid HEXCHAR
	expect(t, c, scanner, "MAIL FROM: root@nsa.gov AUTH=<hey+A>", "501 5.5.4 Malformed AUTH parameter value")
	expect(t, c, scanner, "MAIL FROM: root@nsa.gov AUTH=<hey+A>", "501 5.5.4 Malformed AUTH parameter value")
}

func TestServer_authParam(t *testing.T) {
	be, _, c, scanner, _ := testServerEhlo(t, nil)

	// https://tools.ietf.org/html/rfc4954#section-4
	// >servers that advertise support for this
	// >extension MUST support the AUTH parameter to the MAIL FROM
	// >command even when the client has not authenticated itself to the
	// >server.
	expect(t, c, scanner, "MAIL FROM: root@nsa.gov AUTH=hey+3Da@example.com", "250 ")
	// Go on as usual.
	send(t, c, scanner, "RCPT TO:<root@gchq.gov.uk>")
	send(t, c, scanner, "DATA")
	expect(t, c, scanner, "Hey <3\r\n.", "250 ")

	require.Empty(t, be.messages)
	require.Len(t, be.anonmsgs, 1)
	// Not authenticated: the server behaves as if AUTH=<> was given.
	val := be.anonmsgs[0].Opts.Auth
	require.NotNil(t, val)
	require.Empty(t, *val)
}

// An authenticated client asserts the submitter with AUTH=, a malformed mailbox
// is rejected also without authentication.
func TestServer_authParamAuthenticated(t *testing.T) {
	_, _, c, scanner, _ := testServerEhlo(t, nil)
	expect(t, c, scanner, "MAIL FROM: root@nsa.gov AUTH=nobody", "501 5.5.4 Malformed AUTH parameter mailbox")

	be, _, c, scanner := testServerAuthenticated(t, nil)
	expect(t, c, scanner, "MAIL FROM: root@nsa.gov AUTH=hey+3Da@example.com", "250 ")
	send(t, c, scanner, "RCPT TO:<root@gchq.gov.uk>")
	send(t, c, scanner, "DATA")
	expect(t, c, scanner, "Hey <3\r\n.", "250 ")

	require.Len(t, be.messages, 1)
	val := be.messages[0].Opts.Auth
	require.NotNil(t, val)
	require.Equal(t, "hey=a@example.com", *val)
}

func TestServerRRVS(t *testing.T) {
	be, _, c, scanner, caps := testServerEhlo(t, nil,
		server.WithEnableRRVS(true))

	require.True(t, caps["RRVS"], "missing capability RRVS")

	send(t, c, scanner, "MAIL FROM:<root@nsa.gov>")
	expect(t, c, scanner, "RCPT TO:<root@gchq.gov.uk> RRVS=", "501 5.5.4")
	expect(t, c, scanner, "RCPT TO:<root@gchq.gov.uk> RRVS=1234", "501 5.5.4 ")
	expect(t, c, scanner, "RCPT TO:<root@gchq.gov.uk> RRVS=2014-04-03T23:01:00Z", "250 ")
	expect(t, c, scanner, "RCPT TO:<root@bnd.bund.de> RRVS=2020-03-19T11:13:00Z;ign0r3.th1s;othr_stuff", "250 ")

	// complete the transaction
	send(t, c, scanner, "DATA")
	send(t, c, scanner, "Hey <3\r\n.")

	opts := be.anonmsgs[0].RcptOpts
	require.Len(t, opts, 2)
	// WithinDuration with 0 compares the instants like time.Time.Equal.
	require.WithinDuration(t, time.Date(2014, time.April, 3, 23, 1, 0, 0, time.UTC),
		opts[0].RequireRecipientValidSince, 0)
	require.WithinDuration(t, time.Date(2020, time.March, 19, 11, 13, 0, 0, time.UTC),
		opts[1].RequireRecipientValidSince, 0)
}

func TestServerDELIVERBY(t *testing.T) {
	be, _, c, scanner, caps := testServerEhlo(t, nil,
		server.WithEnableDELIVERBY(true),
		server.WithMinimumDeliverInSeconds(50),
	)

	require.True(t, caps["DELIVERBY 50"], "missing capability DELIVERBY 50")

	// RFC 2852 section 4 puts BY on MAIL FROM, so a bad value must be
	// rejected before a transaction is opened.
	// Syntax errors get 501 5.5.4 (RFC 2852 section 4).
	malformed := []string{
		"BY=",        // no value
		"BY=1234",    // no by-mode
		"BY=123;RT;", // trailing separator
		"BY=0;R",     // zero by-time is a syntax error with mode R
		"BY=-1;R",    // so is a negative one
	}
	for _, param := range malformed {
		res := send(t, c, scanner, "MAIL FROM:<root@nsa.gov> "+param)
		assert.True(t, strings.HasPrefix(res, "501 5.5.4"), "MAIL FROM with %q: want 501 5.5.4, got %q", param, res)
	}

	// A syntactically valid by-time below the server minimum is a different
	// failure: RFC 2852 section 3 requires a 55z reply, section 4 names 555
	// for a permanent server-specific refusal.
	res := send(t, c, scanner, "MAIL FROM:<root@nsa.gov> BY=100;RT")
	assert.True(t, strings.HasPrefix(res, "250 "), "MAIL FROM with BY=100;RT: want 250, got %q", res)
	expect(t, c, scanner, "RSET", "250 ")

	// Values the RFC requires the server to accept: exactly at the minimum
	// with mode R, and zero or negative with mode N (section 4).
	for _, param := range []string{"BY=50;R", "BY=0;N", "BY=-1;N"} {
		res := send(t, c, scanner, "MAIL FROM:<root@nsa.gov> "+param)
		assert.True(t, strings.HasPrefix(res, "250 "), "MAIL FROM with %q: want 250, got %q", param, res)
		expect(t, c, scanner, "RSET", "250 ")
	}

	// The parsed value reaches the backend on the completed transaction.
	expect(t, c, scanner, "MAIL FROM:<root@nsa.gov> BY=100;NT", "250 ")
	expect(t, c, scanner, "RCPT TO:<root@gchq.gov.uk>", "250 ")
	expect(t, c, scanner, "DATA", "354 ")
	expect(t, c, scanner, "Hey <3\r\n.", "250 ")

	require.Len(t, be.anonmsgs, 1)
	opts := be.anonmsgs[0].Opts
	require.NotNil(t, opts)
	require.NotNil(t, opts.DeliverBy)
	require.Equal(t, deltasmtp.DeliverByOptions{
		Seconds: 100,
		Mode:    deltasmtp.DeliverByNotify,
		Trace:   true,
	}, *opts.DeliverBy)
}

func TestServerMTPRIORITY(t *testing.T) {
	be, _, c, scanner, caps := testServerEhlo(t,
		nil, server.WithEnableMTPRIORITY(true),
	)

	require.True(t, caps["MT-PRIORITY"], "missing capability MT-PRIORITY")

	// RFC 6710 section 3 puts MT-PRIORITY on MAIL FROM, so a bad value must
	// be rejected before a transaction is opened.
	malformed := []string{
		"MT-PRIORITY=",
		"MT-PRIORITY=foo",
		"MT-PRIORITY=-10",
		"MT-PRIORITY=10",
	}
	for _, param := range malformed {
		res := send(t, c, scanner, "MAIL FROM:<root@nsa.gov> "+param)
		assert.True(t, strings.HasPrefix(res, "501 5.5.4"), "MAIL FROM with %q: want 501 5.5.4, got %q", param, res)
	}

	// Range boundaries are accepted.
	for _, priority := range []int{-9, 0, 9} {
		res := send(t, c, scanner, fmt.Sprintf("MAIL FROM:<root@nsa.gov> MT-PRIORITY=%d", priority))
		assert.True(t, strings.HasPrefix(res, "250 "), "MAIL FROM with MT-PRIORITY=%d: want 250, got %q", priority, res)
		expect(t, c, scanner, "RSET", "250 ")
	}

	// The value reaches the backend on the completed transaction.
	const expectedPriority = -2

	expect(t, c, scanner, fmt.Sprintf("MAIL FROM:<root@nsa.gov> MT-PRIORITY=%d", expectedPriority), "250 ")
	expect(t, c, scanner, "RCPT TO:<root@gchq.gov.uk>", "250 ")
	expect(t, c, scanner, "DATA", "354 ")
	expect(t, c, scanner, "Hey <3\r\n.", "250 ")

	require.Len(t, be.anonmsgs, 1)
	opts := be.anonmsgs[0].Opts
	require.NotNil(t, opts)
	require.NotNil(t, opts.MTPriority)
	require.Equal(t, expectedPriority, *opts.MTPriority)
}

const (
	dsnEnvelopeID  = "e=mc2"
	dsnEmailRFC822 = "e=mc2@example.com"
	dsnEmailUTF8   = "e=mc2@ドメイン名例.jp"
)

func TestServerDSN(t *testing.T) {
	be, _, c, scanner, caps := testServerEhlo(t, nil,
		server.WithEnableDSN(true),
	)

	require.True(t, caps["DSN"], "missing capability DSN")

	expect(t, c, scanner, "MAIL FROM:<e=mc2@example.com> envID=e+3Dmc2 Ret=hdrs", "250 ")
	expect(t, c, scanner, "RCPT TO:<e=mc2@example.com> ORcpt=Rfc822;e+3Dmc2@example.com Notify=Never", "250 ")
	expect(t, c, scanner,
		"RCPT TO:<e=mc2@example.com> orcpt=Utf-8;e\\x{3D}mc2@\\x{30C9}\\x{30E1}\\x"+
			"{30A4}\\x{30F3}\\x{540D}\\x{4F8B}.jp notify=failure,delay",
		"250 ",
	)

	// go on as usual
	send(t, c, scanner, "DATA")
	expect(t, c, scanner, "Hey <3\r\n.", "250 ")
	require.Empty(t, be.messages)
	require.Len(t, be.anonmsgs, 1)

	msg := be.anonmsgs[0]
	require.Equal(t, deltasmtp.DSNReturnHeaders, msg.Opts.Return)
	require.Equal(t, dsnEnvelopeID, msg.Opts.EnvelopeID)
	require.Equal(t, []string{dsnEmailRFC822, dsnEmailRFC822}, msg.To)

	opts := msg.RcptOpts
	require.Len(t, opts, 2)
	require.Equal(t, []deltasmtp.DSNNotify{deltasmtp.DSNNotifyNever}, opts[0].Notify)
	require.Equal(t, deltasmtp.DSNAddressTypeRFC822, opts[0].OriginalRecipientType)
	require.Equal(t, dsnEmailRFC822, opts[0].OriginalRecipient)
	require.Equal(t, []deltasmtp.DSNNotify{deltasmtp.DSNNotifyFailure, deltasmtp.DSNNotifyDelayed}, opts[1].Notify)
	require.Equal(t, deltasmtp.DSNAddressTypeUTF8, opts[1].OriginalRecipientType)
	require.Equal(t, dsnEmailUTF8, opts[1].OriginalRecipient)
}

func TestServerDSNwithSMTPUTF8(t *testing.T) {
	be, _, c, scanner, caps := testServerEhlo(t, nil,
		server.WithEnableSMTPUTF8(true),
		server.WithEnableDSN(true),
	)

	require.True(t, caps["DSN"], "missing capability DSN")
	require.True(t, caps["SMTPUTF8"], "missing capability SMTPUTF8")

	expect(t, c, scanner, "MAIL FROM:<e=mc2@example.com> ENVID=e+3Dmc2 RET=HDRS SMTPUTF8", "250 ")
	expect(t, c, scanner, "RCPT TO:<e=mc2@example.com> ORCPT=RFC822;e+3Dmc2@example.com NOTIFY=NEVER", "250 ")
	expect(t, c, scanner,
		"RCPT TO:<e=mc2@ドメイン名例.jp> ORCPT=UTF-8;e\\x{3D}mc2@\\x"+
			"{30C9}\\x{30E1}\\x{30A4}\\x{30F3}\\x{540D}\\x{4F8B}.jp NOTIFY=FAILURE,DELAY",
		"250 ",
	)
	expect(t, c, scanner, "RCPT TO:<e=mc2@ドメイン名例.jp> ORCPT=utf-8;e\\x{3D}mc2@ドメイン名例.jp NOTIFY=SUCCESS", "250 ")

	// go on as usual
	send(t, c, scanner, "DATA")
	expect(t, c, scanner, "Hey <3\r\n.", "250 ")
	require.Empty(t, be.messages)
	require.Len(t, be.anonmsgs, 1)

	msg := be.anonmsgs[0]
	require.Equal(t, deltasmtp.DSNReturnHeaders, msg.Opts.Return)
	require.Equal(t, dsnEnvelopeID, msg.Opts.EnvelopeID)
	// Non-ASCII UTF-8 is allowed in TO parameter value
	require.Equal(t, []string{dsnEmailRFC822, dsnEmailUTF8, dsnEmailUTF8}, msg.To)

	opts := msg.RcptOpts
	require.Len(t, opts, 3)
	require.Equal(t, []deltasmtp.DSNNotify{deltasmtp.DSNNotifyNever}, opts[0].Notify)
	require.Equal(t, deltasmtp.DSNAddressTypeRFC822, opts[0].OriginalRecipientType)
	require.Equal(t, dsnEmailRFC822, opts[0].OriginalRecipient)
	require.Equal(t, []deltasmtp.DSNNotify{deltasmtp.DSNNotifyFailure, deltasmtp.DSNNotifyDelayed}, opts[1].Notify)
	require.Equal(t, deltasmtp.DSNAddressTypeUTF8, opts[1].OriginalRecipientType)
	require.Equal(t, dsnEmailUTF8, opts[1].OriginalRecipient)
	// utf-8-addr-unitext form is allowed in ORCPT parameter value
	require.Equal(t, []deltasmtp.DSNNotify{deltasmtp.DSNNotifySuccess}, opts[2].Notify)
	require.Equal(t, deltasmtp.DSNAddressTypeUTF8, opts[2].OriginalRecipientType)
	require.Equal(t, dsnEmailUTF8, opts[2].OriginalRecipient)
}

func TestServerXOORG(t *testing.T) {
	be, _, c, scanner, caps := testServerEhlo(t, nil,
		server.WithEnableXOORG(true),
	)

	require.True(t, caps["XOORG"], "missing capability XOORG")

	expect(t, c, scanner, "MAIL FROM:<e=mc2@example.com> XOORG=test.com", "250 ")
	expect(t, c, scanner, "RCPT TO:<e=mc2@example.com>", "250 ")

	// go on as usual
	send(t, c, scanner, "DATA")
	expect(t, c, scanner, "Hey <3\r\n.", "250 ")
	require.Empty(t, be.messages)
	require.Len(t, be.anonmsgs, 1)

	val := be.anonmsgs[0].Opts.XOORG
	require.NotNil(t, val)
	require.Equal(t, "test.com", *val)
}

// A path longer than RFC 5321 section 4.5.3.1 allows is rejected with 501 Path
// too long (section 4.5.3.1.10), the session goes on.
func TestServer_pathTooLong(t *testing.T) {
	_, _, c, scanner, _ := testServerEhlo(t, nil)
	long := strings.Repeat("l", 65) + "@example.org"

	expect(t, c, scanner, "MAIL FROM:<"+long+">", "501 5.5.4 Path too long")
	expect(t, c, scanner, "VRFY <"+long+">", "501 5.5.4 Path too long")
	expect(t, c, scanner, "MAIL FROM:<root@nsa.gov>", "250 ")
	expect(t, c, scanner, "RCPT TO:<"+long+">", "501 5.5.4 Path too long")
	expect(t, c, scanner, "RCPT TO:<"+strings.Repeat("l", 64)+"@example.org>", "250 ")
}

// Every ESMTP parameter may be given once.
func TestServer_duplicateParameter(t *testing.T) {
	_, _, c, scanner, _ := testServerEhlo(t, nil)

	expect(t, c, scanner, "MAIL FROM:<root@nsa.gov> SIZE=10 SIZE=20", "501 5.5.4 ")
	expect(t, c, scanner, "MAIL FROM:<root@nsa.gov> SIZE=10", "250 ")
	expect(t, c, scanner, "RCPT TO:<root@gchq.gov.uk> RRVS=2020-01-01T00:00:00Z rrvs=2020-01-01T00:00:00Z", "501 5.5.4 ")
}

// VRFY and RCPT only take a mailbox: no user name (RFC 5321 section 3.5.1
// allows one in VRFY) and no <Postmaster> (RFC 5321 section 4.1.1.3 requires
// it in RCPT), see AGENTS.md.
func TestServer_mailboxOnly(t *testing.T) {
	_, _, c, scanner, _ := testServerEhlo(t, nil)

	for _, arg := range []string{"smith@example.org", "<smith@example.org>", "<Postmaster@example.org>"} {
		expect(t, c, scanner, "VRFY "+arg, "252 ")
	}
	for _, arg := range []string{"smith", `"John Smith"`, "Postmaster", "<Postmaster>"} {
		expect(t, c, scanner, "VRFY "+arg, "501 5.5.2 ")
	}

	expect(t, c, scanner, "MAIL FROM:<root@nsa.gov>", "250 ")
	for _, arg := range []string{"<Postmaster>", "<postmaster> NOTIFY=NEVER", "Postmaster", "<smith>"} {
		expect(t, c, scanner, "RCPT TO:"+arg, "501 5.5.2 ")
	}
	expect(t, c, scanner, "RCPT TO:<Postmaster@example.org>", "250 ")
}

// Data gets the envelope of its transaction: the sender, the MAIL options and
// the accepted recipients with their options. It is reset for the next one.
func TestServer_envelope(t *testing.T) {
	be, _, c, scanner := testServerAuthenticated(t, nil, server.WithEnableDSN(true))

	expect(t, c, scanner, "MAIL FROM:<root@nsa.gov> SIZE=5", "250 ")
	expect(t, c, scanner, "RCPT TO:<a@example.org> NOTIFY=NEVER", "250 ")
	expect(t, c, scanner, "RCPT TO:<bad", "501 ") // not in the envelope
	expect(t, c, scanner, "RCPT TO:<b@example.org>", "250 ")
	expect(t, c, scanner, "DATA", "354 ")
	expect(t, c, scanner, "Hey\r\n.", "250 ")

	expect(t, c, scanner, "MAIL FROM:<>", "250 ")
	expect(t, c, scanner, "RCPT TO:<c@example.org>", "250 ")
	expect(t, c, scanner, "DATA", "354 ")
	expect(t, c, scanner, "Ho\r\n.", "250 ")

	require.Len(t, be.messages, 2)
	m := be.messages[0]
	require.Equal(t, "root@nsa.gov", m.From)
	require.Equal(t, int64(5), m.Opts.Size)
	require.Equal(t, []string{"a@example.org", "b@example.org"}, m.To)
	require.Equal(t, []deltasmtp.DSNNotify{deltasmtp.DSNNotifyNever}, m.RcptOpts[0].Notify)
	require.Nil(t, m.RcptOpts[1].Notify)

	m = be.messages[1]
	require.Empty(t, m.From)
	require.Equal(t, []string{"c@example.org"}, m.To)
}
