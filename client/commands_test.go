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
		"RCPT TO:<e=mc2@ドメイン名例.jp> ORCPT=UTF-8;e\\x{3D}mc2@ドメイン名例.jp\r\n", wrote.String())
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
	send := func(t *testing.T, size int, src io.Reader, opts ...Option) string {
		c, wrote := fakeClient("250-localhost\r\n250 CHUNKING\r\n"+strings.Repeat("250 2.0.0 OK\r\n", 8), opts...)
		require.NoError(t, c.ehlo())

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
		out := send(t, len(body), plain(body))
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
		require.NoError(t, c.ehlo())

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
		require.NoError(t, c.ehlo())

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
		require.NoError(t, c.ehlo())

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
			content: func(c *Client, msg string) (*ContentCloser, error) { return c.Bdat(len(msg)) },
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
			require.NoError(t, c.ehlo())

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
