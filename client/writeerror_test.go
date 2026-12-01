package client

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/deltasmtp/internal/idn"
	"github.com/uponusolutions/deltasmtp/tester"
)

var errWrite = errors.New("write failed")

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errWrite }

// failingClient returns a client whose connection fails every write.
func failingClient(ext map[string]string) *Client {
	c := New()
	c.setConn(&tester.FakeConn{ReadWriter: struct {
		io.Reader
		io.Writer
	}{strings.NewReader(""), failingWriter{}}})
	c.session.ext = ext
	return c
}

// A failed write leaves the commands partly sent, the connection is closed so a
// caller (e.g. the mailer) doesn't reuse it.
func TestClientWriteErrorCloses(t *testing.T) {
	pipelining := map[string]string{"PIPELINING": ""}
	for _, tc := range []struct {
		name string
		ext  map[string]string
		run  func(c *Client) error
	}{
		{name: "Cmd", run: func(c *Client) error { _, err := c.cmd(250, "NOOP"); return err }},
		{name: "Noop", run: (*Client).Noop},
		{name: "Mail", run: func(c *Client) error { return c.Mail("a@example.com", nil) }},
		{name: "PipelinedConclude", ext: pipelining, run: func(c *Client) error {
			require.NoError(t, c.Mail("a@example.com", nil)) // buffered
			return c.Conclude()
		}},
		{name: "PipelinedResponse", ext: pipelining, run: func(c *Client) error {
			require.NoError(t, c.Mail("a@example.com", nil)) // buffered
			return c.MailResponse()
		}},
		{name: "Auth", run: func(c *Client) error {
			return c.Auth(saslPlain{})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := failingClient(tc.ext)
			require.ErrorIs(t, tc.run(c), errWrite)
			require.False(t, c.Connected())
		})
	}
}

type saslPlain struct{}

func (saslPlain) Start() (string, []byte, error) { return "PLAIN", []byte("\x00u\x00p"), nil }
func (saslPlain) Next([]byte) ([]byte, error)    { return nil, errors.New("unexpected challenge") }

// Conclude without pending commands has no group to conclude, the next command
// must not fail with ErrPipeliningGroupConcluded.
func TestClientConcludeNothingPending(t *testing.T) {
	c, wrote := fakeClient("250 ok\r\n")
	c.session.ext = map[string]string{"PIPELINING": ""}

	require.NoError(t, c.Conclude())
	require.NoError(t, c.Mail("a@example.com", &deltasmtp.MailOptions{}))
	require.NoError(t, c.MailResponse())
	require.Equal(t, "MAIL FROM:<a@example.com>\r\n", wrote.String())
}

// Hello with pending pipelined replies would read them as the EHLO reply.
func TestClientHelloPending(t *testing.T) {
	c, wrote := fakeClient("250 ok\r\n")
	c.session.ext = map[string]string{"PIPELINING": ""}

	require.NoError(t, c.Mail("a@example.com", nil)) // buffered, pending
	require.ErrorIs(t, c.Hello(), ErrPipeliningNoPendingRequired)
	require.True(t, c.Connected())

	require.NoError(t, c.MailResponse())
	require.Equal(t, "MAIL FROM:<a@example.com>\r\n", wrote.String())
}

// The writers of the client are shared: a ContentCloser of a previous
// connection or message must not write into the current one.
func TestClientStaleContentCloser(t *testing.T) {
	t.Run("NewConnection", func(t *testing.T) {
		c, _ := fakeClient("354 go ahead\r\n")
		old, err := c.Data()
		require.NoError(t, err)
		require.NoError(t, c.Close())

		wrote := &bytes.Buffer{}
		c.setConn(tester.NewFakeConn("", wrote))
		_, err = old.Write([]byte("Subject: old\r\n"))
		require.ErrorIs(t, err, ErrNotConnected)
		require.ErrorIs(t, old.Close(), ErrNotConnected)
		require.NoError(t, c.sender.Flush())
		require.Empty(t, wrote.String())
	})

	t.Run("NewMessage", func(t *testing.T) {
		c, wrote := fakeClient("354 go ahead\r\n354 go ahead\r\n250 queued\r\n")
		old, err := c.Data()
		require.NoError(t, err)
		cur, err := c.Data()
		require.NoError(t, err)

		_, err = old.Write([]byte("old\r\n"))
		require.ErrorIs(t, err, ErrNotConnected)
		_, err = cur.Write([]byte("new\r\n"))
		require.NoError(t, err)
		require.ErrorIs(t, old.Close(), ErrNotConnected)
		require.NoError(t, cur.Close())
		require.Equal(t, "DATA\r\nDATA\r\nnew\r\n.\r\n", wrote.String())
	})
}

// A refusal of the client is permanent, the same command is refused again.
func TestRefusalPermanent(t *testing.T) {
	c, _ := fakeClient("")
	c.session.ext = map[string]string{}
	err := c.Mail("a@example.com", &deltasmtp.MailOptions{SMTPUTF8: true})
	require.ErrorIs(t, err, ErrRefused)
	require.True(t, deltasmtp.Failure{Error: err}.Permanent())
}

// Closing the content twice returns ErrContentClosed, like a write after close.
func TestContentClosedTwice(t *testing.T) {
	c, _ := fakeClient("354 go ahead\r\n250 queued\r\n")
	w, err := c.Data()
	require.NoError(t, err)
	require.NoError(t, w.Close())
	require.ErrorIs(t, w.Close(), ErrContentClosed)
	_, err = w.Write([]byte("x"))
	require.ErrorIs(t, err, ErrContentClosed)
}

// RFC 3030 section 2: after a rejected BDAT chunk the client sends nothing
// more, the rejection is returned until Close and the connection stays usable.
func TestClientBdatNothingAfterRejection(t *testing.T) {
	c, wrote := fakeClient("554 5.6.0 rejected\r\n250 reset\r\n", WithChunkingBufferSize(0))
	c.session.ext = map[string]string{"CHUNKING": ""}

	w, err := c.Bdat(-1)
	require.NoError(t, err)
	_, err = w.Write([]byte("a"))
	require.Equal(t, 554, deltasmtp.StatusCode(err))
	_, err = w.Write([]byte("b"))
	require.Equal(t, 554, deltasmtp.StatusCode(err))
	require.Equal(t, 554, deltasmtp.StatusCode(w.Close()))

	require.True(t, c.Connected())
	require.NoError(t, c.Reset())
	require.Equal(t, "BDAT 1\r\naRSET\r\n", wrote.String())
}

// A message shorter than its announced size isn't padded, it fails and the
// connection, with a chunk that can't be finished, is closed.
func TestClientBdatShortMessage(t *testing.T) {
	c, wrote := fakeClient("")
	c.session.ext = map[string]string{"CHUNKING": ""}

	w, err := c.Bdat(5)
	require.NoError(t, err)
	_, err = w.Write([]byte("abc"))
	require.NoError(t, err)
	require.ErrorIs(t, w.Close(), ErrContentSize)
	require.False(t, c.Connected())
	require.NotContains(t, wrote.String(), "\x00")
}

// RFC 1870 has no negative size, it is refused before anything is sent.
func TestClientMailNegativeSize(t *testing.T) {
	c, wrote := fakeClient("")
	c.session.ext = map[string]string{"SIZE": ""}
	err := c.Mail("a@example.com", &deltasmtp.MailOptions{Size: -1})
	require.ErrorIs(t, err, ErrRefused)
	require.Empty(t, wrote.String())
	require.True(t, c.Connected())
}

// RFC 5321 section 4.2: a reply may be only the code.
func TestClientCodeOnlyReply(t *testing.T) {
	c, _ := fakeClient("250\r\n250-first\r\n250\r\n")
	require.NoError(t, c.Noop())
	require.NoError(t, c.Noop())
	require.True(t, c.Connected())
}

// After the connection is gone (421, I/O error, Close) the extensions are
// kept: Content falls through to Bdat, which must not panic.
func TestClientBdatAfterClose(t *testing.T) {
	c, _ := fakeClient("")
	c.session.ext = map[string]string{"CHUNKING": ""}
	require.NoError(t, c.Close())
	_, err := c.Content(10)
	require.ErrorIs(t, err, ErrNotConnected)
	_, err = c.Bdat(0)
	require.ErrorIs(t, err, ErrNotConnected)
}

// A message longer than its announced size fails before the LAST chunk is
// completed: the server must not get (and accept) a cut off message.
func TestClientBdatTooLong(t *testing.T) {
	c, wrote := fakeClient("")
	c.session.ext = map[string]string{"CHUNKING": ""}

	w, err := c.Bdat(5)
	require.NoError(t, err)
	_, err = w.Write([]byte("abc"))
	require.NoError(t, err)
	_, err = w.Write([]byte("defgh"))
	require.ErrorIs(t, err, ErrContentSize)
	require.False(t, c.Connected())
	require.NotContains(t, wrote.String(), "de", "the chunk stays incomplete")
}

// A negative dial timeout disables it like zero (net.Dialer would fail at once).
func TestClientNegativeDialTimeout(t *testing.T) {
	addr := (&tester.FakeServer{}).Listen(t)
	c := New(WithDialTimeout(-1))
	require.NoError(t, c.Dial(t.Context(), addr))
	require.NoError(t, c.Close())
}

// EHLO needs a domain: an empty local name fails Hello instead of sending "EHLO ".
func TestClientEmptyLocalName(t *testing.T) {
	c, wrote := fakeClient("250 ok\r\n", WithLocalName(""))
	require.ErrorContains(t, c.Hello(), "must not be empty")
	require.Empty(t, wrote.String())
	require.False(t, c.Connected())
}

// An internationalized local name is sent as A-labels: the server may not
// support SMTPUTF8. An invalid one fails Hello, nothing is sent.
func TestClientIDNLocalName(t *testing.T) {
	c, wrote := fakeClient("250 ok\r\n", WithLocalName("mail.bücher.de"))
	require.NoError(t, c.Hello())
	require.Equal(t, "EHLO mail.xn--bcher-kva.de\r\n", wrote.String())

	// HELO after a server without EHLO gets the A-labels as well.
	c, wrote = fakeClient("502 no EHLO\r\n250 ok\r\n", WithLocalName("mail.bücher.de"))
	require.NoError(t, c.Hello())
	require.Equal(t, "EHLO mail.xn--bcher-kva.de\r\nHELO mail.xn--bcher-kva.de\r\n", wrote.String())

	// A configuration error, not a refusal: a permanent error would bounce mail.
	c, wrote = fakeClient("250 ok\r\n", WithLocalName("ü-.de"))
	err := c.Hello()
	require.ErrorIs(t, err, idn.ErrInvalid)
	require.NotErrorIs(t, err, ErrRefused)
	require.True(t, deltasmtp.Failure{Error: err}.Temporary())
	require.Empty(t, wrote.String())
	require.False(t, c.Connected())
}
