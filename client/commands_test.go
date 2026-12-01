package client

import (
	"bytes"
	"io"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/uponusolutions/deltasmtp"
)

func TestClientXtext(t *testing.T) {
	c, wrote := fakeClient("220 hello world\r\n250 ok\r\n250 ok")

	c.session.ext = map[string]string{"AUTH": "PLAIN", "DSN": ""}
	email := "e=mc2@example.com"
	require.Error(t, c.Mail(email, &deltasmtp.MailOptions{Auth: &email}))
	require.NoError(t, c.Rcpt(email, &deltasmtp.RcptOptions{
		OriginalRecipientType: deltasmtp.DSNAddressTypeUTF8,
		OriginalRecipient:     email,
	}))
	require.NoError(t, c.Close())
	require.Equal(t, "MAIL FROM:<e=mc2@example.com> AUTH=e+3Dmc2@example.com\r\n"+
		"RCPT TO:<e=mc2@example.com> ORCPT=UTF-8;e\\x{3D}mc2@example.com\r\n", wrote.String())
}

func TestClientDSN(t *testing.T) {
	const (
		envelopeID  = "e=mc2"
		emailRFC822 = "e=mc2@example.com"
		emailUTF8   = "e=mc2@ドメイン名例.jp"
	)
	c, wrote := fakeClient("220 hello world\r\n250 ok\r\n250 ok\r\n250 ok\r\n250 ok\r\n")

	c.session.ext = map[string]string{"DSN": ""}
	require.Error(t, c.Mail(emailRFC822, &deltasmtp.MailOptions{
		Return:     deltasmtp.DSNReturnHeaders,
		EnvelopeID: envelopeID,
	}))
	require.NoError(t, c.Rcpt(emailRFC822, &deltasmtp.RcptOptions{
		OriginalRecipientType: deltasmtp.DSNAddressTypeRFC822,
		OriginalRecipient:     emailRFC822,
		Notify:                []deltasmtp.DSNNotify{deltasmtp.DSNNotifyNever},
	}))
	require.NoError(t, c.Rcpt(emailRFC822, &deltasmtp.RcptOptions{
		OriginalRecipientType: deltasmtp.DSNAddressTypeUTF8,
		OriginalRecipient:     emailUTF8,
		Notify:                []deltasmtp.DSNNotify{deltasmtp.DSNNotifyFailure, deltasmtp.DSNNotifyDelayed},
	}))
	// The transaction doesn't use SMTPUTF8, the domain is sent as A-labels
	// although the server supports it (RFC 6531 section 3.2).
	c.session.ext["SMTPUTF8"] = ""
	require.NoError(t, c.Rcpt(emailUTF8, &deltasmtp.RcptOptions{
		OriginalRecipientType: deltasmtp.DSNAddressTypeUTF8,
		OriginalRecipient:     emailUTF8,
	}))
	require.NoError(t, c.Close())
	require.Equal(t, "MAIL FROM:<e=mc2@example.com> RET=HDRS ENVID=e+3Dmc2\r\n"+
		"RCPT TO:<e=mc2@example.com> NOTIFY=NEVER ORCPT=RFC822;e+3Dmc2@example.com\r\n"+
		"RCPT TO:<e=mc2@example.com> NOTIFY=FAILURE,DELAY ORCPT=UTF-8;e\\x{3D}mc2@"+
		"\\x{30C9}\\x{30E1}\\x{30A4}\\x{30F3}\\x{540D}\\x{4F8B}.jp\r\n"+
		"RCPT TO:<e=mc2@xn--eckwd4c7cu47r2wf.jp> ORCPT=UTF-8;e\\x{3D}mc2@ドメイン名例.jp\r\n", wrote.String())
}

// TestClientMailParams checks MAIL parameters of extensions. The MAIL reply is
// the greeting, so the result of Mail is ignored.
func TestClientMailParams(t *testing.T) {
	priority := 6
	empty, identity := "", "ä=b@example.com"
	for _, tc := range []struct {
		ext  string
		opts *deltasmtp.MailOptions
		want string
	}{
		{"DELIVERBY", &deltasmtp.MailOptions{DeliverBy: &deltasmtp.DeliverByOptions{
			Seconds: 100,
			Mode:    deltasmtp.DeliverByReturn,
			Trace:   true,
		}}, "MAIL FROM:<root@nsa.gov> BY=100;RT\r\n"},
		{"MT-PRIORITY", &deltasmtp.MailOptions{MTPriority: &priority}, "MAIL FROM:<root@nsa.gov> MT-PRIORITY=6\r\n"},
		{"AUTH", &deltasmtp.MailOptions{Auth: &empty}, "MAIL FROM:<root@nsa.gov> AUTH=<>\r\n"},
		{"AUTH", &deltasmtp.MailOptions{Auth: &identity}, "MAIL FROM:<root@nsa.gov> AUTH=+C3+A4+3Db@example.com\r\n"},
		{"8BITMIME", nil, "MAIL FROM:<root@nsa.gov> BODY=8BITMIME\r\n"},
		{"8BITMIME", &deltasmtp.MailOptions{Body: deltasmtp.Body7Bit}, "MAIL FROM:<root@nsa.gov> BODY=7BIT\r\n"},
		{"8BITMIME", &deltasmtp.MailOptions{Body: deltasmtp.Body8BitMIME}, "MAIL FROM:<root@nsa.gov> BODY=8BITMIME\r\n"},
		{"", &deltasmtp.MailOptions{Body: deltasmtp.Body7Bit}, "MAIL FROM:<root@nsa.gov>\r\n"},
	} {
		t.Run(tc.ext, func(t *testing.T) {
			c, wrote := fakeClient("220 hello world\r\n250 ok\r\n")
			c.session.ext = map[string]string{tc.ext: ""}
			_ = c.Mail("root@nsa.gov", tc.opts)
			_ = c.Close()
			require.Equal(t, tc.want, wrote.String())
		})
	}
}

// TestClientMailDeliverByRefused checks that an invalid BY parameter is refused.
func TestClientMailDeliverByRefused(t *testing.T) {
	c, wrote := fakeClient("")
	c.session.ext = map[string]string{"DELIVERBY": ""}
	for _, by := range []deltasmtp.DeliverByOptions{
		{Seconds: 10},            // no mode
		{Seconds: 10, Mode: "X"}, // unknown mode
		{Seconds: 0, Mode: deltasmtp.DeliverByReturn},  // return needs at least 1 second
		{Seconds: -1, Mode: deltasmtp.DeliverByReturn}, // return needs at least 1 second
	} {
		require.ErrorIs(t, c.Mail("a@example.org", &deltasmtp.MailOptions{DeliverBy: &by}), ErrRefused, by)
	}
	require.Empty(t, wrote.String())
}

// Malformed option values are refused with every server, also one without the
// extension: they are mistakes of the caller, a valid value is left out there.
func TestClientMalformedOptionsWithoutExtension(t *testing.T) {
	prio := 10
	c, wrote := fakeClient("250 OK\r\n250 OK\r\n")
	c.session.ext = map[string]string{}
	for _, opts := range []*deltasmtp.MailOptions{
		{Return: "X"},
		{EnvelopeID: "é"},
		{DeliverBy: &deltasmtp.DeliverByOptions{Seconds: 10}},
		{MTPriority: &prio},
	} {
		require.ErrorIs(t, c.Mail("a@example.org", opts), ErrRefused, opts)
	}
	for _, opts := range []*deltasmtp.RcptOptions{
		{Notify: []deltasmtp.DSNNotify{deltasmtp.DSNNotifyNever, deltasmtp.DSNNotifySuccess}},
		{OriginalRecipient: "a@example.org"}, // no type
		{OriginalRecipient: "jösé@example.org", OriginalRecipientType: deltasmtp.DSNAddressTypeRFC822},
		{OriginalRecipient: "j\xffo@example.org", OriginalRecipientType: deltasmtp.DSNAddressTypeUTF8},
	} {
		require.ErrorIs(t, c.Rcpt("b@example.org", opts), ErrRefused, opts)
	}
	require.Empty(t, wrote.String())

	// Valid values are left out without the extensions.
	prio = 3
	require.NoError(t, c.Mail("a@example.org", &deltasmtp.MailOptions{
		Return: deltasmtp.DSNReturnFull, EnvelopeID: "id", MTPriority: &prio,
		DeliverBy: &deltasmtp.DeliverByOptions{Seconds: 10, Mode: deltasmtp.DeliverByNotify},
	}))
	require.NoError(t, c.Rcpt("b@example.org", &deltasmtp.RcptOptions{
		Notify:                []deltasmtp.DSNNotify{deltasmtp.DSNNotifyNever},
		OriginalRecipient:     "jösé@example.org",
		OriginalRecipientType: deltasmtp.DSNAddressTypeUTF8,
	}))
	require.Equal(t, "MAIL FROM:<a@example.org>\r\nRCPT TO:<b@example.org>\r\n", wrote.String())
}

// TestClientMailBodyRefused checks that a BODY the client can't send is refused.
func TestClientMailBodyRefused(t *testing.T) {
	c, wrote := fakeClient("")
	c.session.ext = map[string]string{"BINARYMIME": "", "CHUNKING": ""}
	require.ErrorIs(t, c.Mail("a@example.org", &deltasmtp.MailOptions{Body: deltasmtp.BodyBinaryMIME}), ErrRefused)
	require.ErrorIs(t, c.Mail("a@example.org", &deltasmtp.MailOptions{Body: deltasmtp.Body8BitMIME}), ErrRefused)
	require.Empty(t, wrote.String())
}

// TestMailVerifyUTF8 checks that SMTPUTF8 is only sent if requested.
func TestMailVerifyUTF8(t *testing.T) {
	c, wrote := fakeClient("250 OK\r\n250 OK\r\n250 OK\r\n250 OK\r\n")
	c.session.ext = map[string]string{}

	require.ErrorContains(t, c.Mail("a@example.org", &deltasmtp.MailOptions{SMTPUTF8: true}),
		"server does not support SMTPUTF8")
	require.ErrorContains(t, c.Verify("a@example.org", &deltasmtp.VrfyOptions{SMTPUTF8: true}),
		"server does not support SMTPUTF8")

	// Not sent unless requested.
	c.session.ext["SMTPUTF8"] = ""
	require.NoError(t, c.Mail("a@example.org", nil))
	require.NoError(t, c.Verify("a@example.org", &deltasmtp.VrfyOptions{}))

	require.NoError(t, c.Mail("jösé@example.org", &deltasmtp.MailOptions{SMTPUTF8: true}))
	require.NoError(t, c.Verify("jösé@example.org", &deltasmtp.VrfyOptions{SMTPUTF8: true}))
	require.NoError(t, c.Close())

	require.Equal(t, "MAIL FROM:<a@example.org>\r\n"+
		"VRFY a@example.org\r\n"+
		"MAIL FROM:<jösé@example.org> SMTPUTF8\r\n"+
		"VRFY jösé@example.org SMTPUTF8\r\n", wrote.String())
}

func TestClientChunking(t *testing.T) {
	require.True(t, DefaultConfig().chunking)
	require.Equal(t, 2<<20, DefaultConfig().chunkingBufferSize)

	body := strings.Repeat("x", 3<<20)

	// send connects a client with opts to a fake CHUNKING server, sends body
	// and returns what was written to the server.
	send := func(t *testing.T, size int64, src io.Reader, opts ...Option) string {
		c, wrote := fakeClient("250-localhost\r\n250 CHUNKING\r\n"+strings.Repeat("250 2.0.0 OK\r\n", 8), opts...)
		require.NoError(t, c.ehlo(c.cfg.localName))

		w, err := c.Content(size)
		require.NoError(t, err)
		_, err = io.Copy(w, src)
		require.NoError(t, err)
		require.NoError(t, w.Close())
		return wrote.String()
	}
	// hides WriterTo of strings.Reader, so io.Copy uses ReadFrom of the writer
	plain := func(s string) io.Reader { return struct{ io.Reader }{strings.NewReader(s)} }

	t.Run("known size is sent as single chunk", func(t *testing.T) {
		out := send(t, int64(len(body)), plain(body))
		require.Equal(t, 1, strings.Count(out, "BDAT "))
		require.Contains(t, out, "BDAT "+strconv.Itoa(len(body))+" LAST\r\n")
	})

	t.Run("unknown size is chunked by the default buffer", func(t *testing.T) {
		out := send(t, 0, plain(body))
		require.Equal(t, 2, strings.Count(out, "BDAT "))
		require.Contains(t, out, "BDAT "+strconv.Itoa(2<<20)+"\r\n")
		require.Contains(t, out, "BDAT "+strconv.Itoa(len(body)-2<<20)+" LAST\r\n")
	})

	t.Run("unknown size is chunked by a configured buffer", func(t *testing.T) {
		out := send(t, 0, plain(body), WithChunkingBufferSize(1<<20))
		// the third full buffer is the last chunk, no empty "BDAT 0 LAST" follows
		require.Equal(t, 2, strings.Count(out, "BDAT "+strconv.Itoa(1<<20)+"\r\n"))
		require.Equal(t, 1, strings.Count(out, "BDAT "+strconv.Itoa(1<<20)+" LAST\r\n"))
		require.Equal(t, 3, strings.Count(out, "BDAT "))
	})

	t.Run("a pooled buffer is used without its old content", func(t *testing.T) {
		// larger than needed and full of stale data of another message
		stale := bytes.Repeat([]byte("J"), 4<<20)
		chunkingBuffers.Put(&stale)

		out := send(t, 0, plain("abc"))
		require.Contains(t, out, "BDAT 3 LAST\r\nabc")
		require.NotContains(t, out, "J")
	})

	t.Run("the buffer is released when the content is closed", func(t *testing.T) {
		c, _ := fakeClient("250-localhost\r\n250 CHUNKING\r\n250 2.0.0 OK\r\n")
		require.NoError(t, c.ehlo(c.cfg.localName))

		w, err := c.Bdat(0)
		require.NoError(t, err)
		require.NotNil(t, w.chunkingBuffer)
		_, err = io.WriteString(w, "abc")
		require.NoError(t, err)
		require.NoError(t, w.Close())
		require.Nil(t, w.chunkingBuffer)

		// the buffer may be in use elsewhere, writes must not reach it
		_, err = io.WriteString(w, "def")
		require.ErrorIs(t, err, ErrContentClosed)
		_, err = w.ReadFrom(strings.NewReader("def"))
		require.ErrorIs(t, err, ErrContentClosed)
	})

	t.Run("the buffer is released when the connection is gone", func(t *testing.T) {
		c, _ := fakeClient("250-localhost\r\n250 CHUNKING\r\n")
		require.NoError(t, c.ehlo(c.cfg.localName))

		w, err := c.Bdat(0)
		require.NoError(t, err)
		_, err = io.WriteString(w, "abc")
		require.NoError(t, err)
		require.NoError(t, c.Close())

		require.ErrorIs(t, w.Close(), ErrNotConnected)
		require.Nil(t, w.chunkingBuffer)
		_, err = w.ReadFrom(strings.NewReader("def"))
		require.ErrorIs(t, err, ErrContentClosed)
	})

	t.Run("zero buffer size disables buffering", func(t *testing.T) {
		out := send(t, 0, strings.NewReader("abc"), WithChunkingBufferSize(0))
		require.Contains(t, out, "BDAT 3\r\nabcBDAT 0 LAST\r\n")
	})

	t.Run("disabled chunking uses DATA", func(t *testing.T) {
		c, wrote := fakeClient("250-localhost\r\n250 CHUNKING\r\n354 go ahead\r\n250 2.0.0 OK\r\n", WithEnableCHUNKING(false))
		require.NoError(t, c.ehlo(c.cfg.localName))

		w, err := c.Content(3)
		require.NoError(t, err)
		_, err = io.WriteString(w, "abc")
		require.NoError(t, err)
		require.NoError(t, w.Close())
		require.Contains(t, wrote.String(), "DATA\r\nabc\r\n.\r\n")
		require.NotContains(t, wrote.String(), "BDAT")

		_, err = c.Bdat(0)
		require.ErrorContains(t, err, "chunking is disabled")
	})
}

// The writers of the message content are reused for every message of a
// connection, a message must not leave state behind for the next one. The
// first message ends in the middle of a line, the leading dot of the second
// still has to be stuffed.
func TestClientContentWritersReused(t *testing.T) {
	messages := []string{"no newline", ".dot\r\n"}

	tests := []struct {
		name    string
		ext     string
		reply   string // to the start and the end of a message
		content func(c *Client, msg string) (*ContentCloser, error)
		opts    []Option
		want    []string
	}{
		{
			name:    "DATA",
			ext:     "8BITMIME",
			reply:   "354 go ahead\r\n250 2.0.0 OK\r\n",
			content: func(c *Client, _ string) (*ContentCloser, error) { return c.Data() },
			want:    []string{"DATA\r\nno newline\r\n.\r\n", "DATA\r\n..dot\r\n.\r\n"},
		},
		{
			name:    "BDAT known size",
			ext:     "CHUNKING",
			reply:   "250 2.0.0 OK\r\n",
			content: func(c *Client, msg string) (*ContentCloser, error) { return c.Bdat(int64(len(msg))) },
			want:    []string{"BDAT 10 LAST\r\nno newline", "BDAT 6 LAST\r\n.dot\r\n"},
		},
		{
			name:    "BDAT buffered",
			ext:     "CHUNKING",
			reply:   "250 2.0.0 OK\r\n",
			content: func(c *Client, _ string) (*ContentCloser, error) { return c.Bdat(0) },
			want:    []string{"BDAT 10 LAST\r\nno newline", "BDAT 6 LAST\r\n.dot\r\n"},
		},
		{
			name:    "BDAT unbuffered",
			ext:     "CHUNKING",
			reply:   "250 2.0.0 OK\r\n250 2.0.0 OK\r\n",
			content: func(c *Client, _ string) (*ContentCloser, error) { return c.Bdat(0) },
			opts:    []Option{WithChunkingBufferSize(0)},
			want:    []string{"BDAT 10\r\nno newlineBDAT 0 LAST\r\n", "BDAT 6\r\n.dot\r\nBDAT 0 LAST\r\n"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c, wrote := fakeClient("250-localhost\r\n250 "+tc.ext+"\r\n"+strings.Repeat(tc.reply, len(messages)), tc.opts...)
			require.NoError(t, c.ehlo(c.cfg.localName))

			for _, msg := range messages {
				w, err := tc.content(c, msg)
				require.NoError(t, err)
				_, err = io.WriteString(w, msg)
				require.NoError(t, err)
				require.NoError(t, w.Close())
			}

			_, out, _ := strings.Cut(wrote.String(), "\r\n") // without EHLO
			require.Equal(t, strings.Join(tc.want, ""), out)
		})
	}
}

func TestGetChunkingBuffer(t *testing.T) {
	small := make([]byte, 10)
	chunkingBuffers.Put(&small)

	// a pooled buffer that is too small is never returned
	b := getChunkingBuffer(100)
	require.GreaterOrEqual(t, cap(*b), 100)
	require.GreaterOrEqual(t, len(*b), 100)
}

// TestClientPipelinedResponses sends command groups (RFC 2920) and reads the
// replies with the Response methods, each matched to its command by position.
func TestClientPipelinedResponses(t *testing.T) {
	c, wrote := fakeClient(crlf(`250 2.0.0 ok
550 5.1.1 unknown
554 5.5.1 no valid recipients
250 2.0.0 ok
250 2.0.0 ok
252 2.5.0 maybe
250 2.0.0 ok
421 4.7.0 bye
`))
	c.session.ext = map[string]string{"PIPELINING": ""}

	// MAIL, RCPT and DATA in one group, DATA ends it.
	require.NoError(t, c.Mail("a@example.org", nil))
	require.NoError(t, c.Rcpt("b@example.org", nil))
	_, err := c.Content(0)
	require.ErrorIs(t, err, ErrContentPending)
	require.ErrorIs(t, c.Noop(), ErrPipeliningGroupConcluded)
	require.NoError(t, c.MailResponse())
	require.Equal(t, 550, deltasmtp.StatusCode(c.RcptResponse()))
	_, err = c.ContentResponse(0)
	require.Equal(t, 554, deltasmtp.StatusCode(err))
	require.ErrorIs(t, c.NoopResponse(), ErrPipeliningNothingPending)

	// RSET may be anywhere in a group, NOOP and VRFY end one.
	require.NoError(t, c.Reset())
	require.NoError(t, c.Noop())
	require.NoError(t, c.ResetResponse())
	require.NoError(t, c.NoopResponse())
	require.NoError(t, c.Verify("b@example.org", nil))
	require.NoError(t, c.VerifyResponse())

	// ClearResponses stops at a 421, the connection is closed.
	require.NoError(t, c.Mail("a@example.org", nil))
	require.NoError(t, c.Rcpt("b@example.org", nil))
	require.NoError(t, c.Conclude())
	require.Equal(t, 421, deltasmtp.StatusCode(c.ClearResponses()))
	require.False(t, c.Connected())

	require.Equal(t, crlf(`MAIL FROM:<a@example.org>
RCPT TO:<b@example.org>
DATA
RSET
NOOP
VRFY b@example.org
MAIL FROM:<a@example.org>
RCPT TO:<b@example.org>
`), wrote.String())
}

// A server accepting a pipelined DATA (354) waits for the message:
// ClearResponses closes the connection instead of leaving it out of sync.
func TestClientClearResponsesData(t *testing.T) {
	c, wrote := fakeClient(crlf(`550 5.1.1 unknown sender
550 5.1.1 unknown
354 Start mail input
`))
	c.session.ext = map[string]string{"PIPELINING": ""}

	require.NoError(t, c.Mail("a@example.org", nil))
	require.NoError(t, c.Rcpt("b@example.org", nil))
	_, err := c.Content(0)
	require.ErrorIs(t, err, ErrContentPending)
	require.ErrorIs(t, c.ClearResponses(), ErrDataDiscarded)
	require.False(t, c.Connected())
	require.ErrorIs(t, c.Reset(), ErrNotConnected)

	require.Equal(t, crlf(`MAIL FROM:<a@example.org>
RCPT TO:<b@example.org>
DATA
`), wrote.String())
}

// REQUIRETLS is refused without TLS even if the server supports it (RFC 8689
// section 2), nothing is sent.
func TestClientRequireTLSPlain(t *testing.T) {
	c, wrote := fakeClient("")
	c.session.ext = map[string]string{"REQUIRETLS": ""}
	require.ErrorIs(t, c.Mail("a@example.org", &deltasmtp.MailOptions{RequireTLS: true}), ErrRefused)
	require.Empty(t, wrote.String())
	require.True(t, c.Connected())
}

// Without SMTPUTF8 an internationalized domain is sent as A-labels, the local
// part as it is; with SMTPUTF8 (of the command, or for RCPT of its MAIL) the
// address is sent unchanged.
// A refused MAIL with SMTPUTF8 doesn't leave the transaction's SMTPUTF8 for
// RCPT, neither does a transaction ended by RSET: the domain is sent as A-labels.
func TestClientIDNSMTPUTF8Flag(t *testing.T) {
	c, wrote := fakeClient(strings.Repeat("250 2.0.0 ok\r\n", 4), WithEnablePIPELINING(false))
	c.session.ext = map[string]string{} // no SMTPUTF8
	require.ErrorIs(t, c.Mail("alice@example.com", &deltasmtp.MailOptions{SMTPUTF8: true}), ErrRefused)
	require.NoError(t, c.Rcpt("bob@bücher.de", nil))
	require.Equal(t, "RCPT TO:<bob@xn--bcher-kva.de>\r\n", wrote.String())

	wrote.Reset()
	c.session.ext = map[string]string{"SMTPUTF8": ""}
	require.NoError(t, c.Mail("alice@example.com", &deltasmtp.MailOptions{SMTPUTF8: true}))
	require.NoError(t, c.Reset())
	require.NoError(t, c.Rcpt("bob@bücher.de", nil))
	require.Equal(t, "MAIL FROM:<alice@example.com> SMTPUTF8\r\nRSET\r\nRCPT TO:<bob@xn--bcher-kva.de>\r\n",
		wrote.String())
}

func TestClientIDN(t *testing.T) {
	c, wrote := fakeClient(strings.Repeat("250 2.0.0 ok\r\n", 4))
	c.session.ext = map[string]string{}
	require.NoError(t, c.Mail("alice@bücher.de", nil))
	require.NoError(t, c.Rcpt("jörg@müller.de", nil))
	require.NoError(t, c.Verify("<bob@bücher.de>", nil))
	require.NoError(t, c.Verify("bob@bücher.de", nil))
	require.Equal(t, crlf(`MAIL FROM:<alice@xn--bcher-kva.de>
RCPT TO:<jörg@xn--mller-kva.de>
VRFY <bob@xn--bcher-kva.de>
VRFY bob@xn--bcher-kva.de
`), wrote.String())

	c, wrote = fakeClient(strings.Repeat("250 2.0.0 ok\r\n", 3))
	c.session.ext = map[string]string{"SMTPUTF8": ""}
	require.NoError(t, c.Mail("alice@bücher.de", &deltasmtp.MailOptions{SMTPUTF8: true}))
	require.NoError(t, c.Rcpt("jörg@müller.de", nil))
	require.NoError(t, c.Verify("bob@bücher.de", &deltasmtp.VrfyOptions{SMTPUTF8: true}))
	require.Equal(t, crlf(`MAIL FROM:<alice@bücher.de> SMTPUTF8
RCPT TO:<jörg@müller.de>
VRFY bob@bücher.de SMTPUTF8
`), wrote.String())

	// A server supporting SMTPUTF8, but the commands don't use it: RFC 5321 only
	// allows ASCII domains then (RFC 6531 section 3.2). RCPT follows its MAIL.
	c, wrote = fakeClient(strings.Repeat("250 2.0.0 ok\r\n", 5))
	c.session.ext = map[string]string{"SMTPUTF8": ""}
	require.NoError(t, c.Mail("alice@bücher.de", nil))
	require.NoError(t, c.Rcpt("jörg@müller.de", nil))
	require.NoError(t, c.Verify("bob@bücher.de", nil))
	require.NoError(t, c.Mail("alice@bücher.de", &deltasmtp.MailOptions{SMTPUTF8: true}))
	require.NoError(t, c.Rcpt("jörg@müller.de", nil))
	require.Equal(t, crlf(`MAIL FROM:<alice@xn--bcher-kva.de>
RCPT TO:<jörg@xn--mller-kva.de>
VRFY bob@xn--bcher-kva.de
MAIL FROM:<alice@bücher.de> SMTPUTF8
RCPT TO:<jörg@müller.de>
`), wrote.String())

	// An invalid domain is refused, nothing is sent.
	c, wrote = fakeClient("")
	c.session.ext = map[string]string{}
	require.ErrorIs(t, c.Mail("alice@ü-.de", nil), ErrRefused)
	require.ErrorIs(t, c.Rcpt("bob@ü-.de", nil), ErrRefused)
	require.ErrorIs(t, c.Verify("bob@ü-.de", nil), ErrRefused)
	require.Empty(t, wrote.String())
	require.True(t, c.Connected())
}

// VRFY takes an address with both angle brackets or none, nothing is sent otherwise.
func TestClientVerifyBrackets(t *testing.T) {
	c, wrote := fakeClient("252 2.1.5 maybe\r\n252 2.1.5 maybe\r\n")
	c.session.ext = map[string]string{}
	require.ErrorIs(t, c.Verify("<bob@example.org", nil), ErrRefused)
	require.ErrorIs(t, c.Verify("bob@example.org>", nil), ErrRefused)
	require.Empty(t, wrote.String())
	require.NoError(t, c.Verify("<bob@example.org>", nil))
	require.NoError(t, c.Verify("bob@example.org", nil))
	require.Equal(t, "VRFY <bob@example.org>\r\nVRFY bob@example.org\r\n", wrote.String())
}

// WriteString writes a string larger than the copy buffer in parts, unchanged.
func TestContentCloser_WriteString(t *testing.T) {
	body := strings.Repeat("0123456789abcdef", 5000) // 80000 bytes, more than 32 KiB

	c, wrote := fakeClient("250-localhost\r\n250 CHUNKING\r\n250 2.0.0 OK\r\n")
	require.NoError(t, c.ehlo(c.cfg.localName))

	w, err := c.Bdat(int64(len(body)))
	require.NoError(t, err)
	n, err := w.WriteString(body)
	require.NoError(t, err)
	require.Equal(t, len(body), n)
	require.NoError(t, w.Close())
	require.Contains(t, wrote.String(), "BDAT "+strconv.Itoa(len(body))+" LAST\r\n"+body)

	_, err = w.WriteString("def")
	require.ErrorIs(t, err, ErrContentClosed)
}
