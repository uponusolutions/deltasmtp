package client

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/textproto"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/deltasmtp/internal/smtpreader"
	"github.com/uponusolutions/deltasmtp/internal/smtpwriter"
	"github.com/uponusolutions/deltasmtp/tester"

	"github.com/uponusolutions/go-sasl"
)

func TestBasic(t *testing.T) {
	cmdbuf := &bytes.Buffer{}
	fake := tester.NewFakeConn(crlf(basicServer), cmdbuf)

	c := &Client{
		session:  session{conn: fake},
		receiver: smtpreader.NewReceiver(fake, 4096, 0, 0),
		sender:   smtpwriter.NewSender(fake, 4096),
		cfg: Config{
			localName: "localhost",
		},
	}

	require.NoError(t, c.helo(c.cfg.localName))
	require.Error(t, c.ehlo(c.cfg.localName), "expected first EHLO to fail")
	require.NoError(t, c.ehlo(c.cfg.localName))

	args, ok := c.Extension("aUtH")
	require.True(t, ok, "expected AUTH supported")
	require.Equal(t, "LOGIN PLAIN", args)
	_, ok = c.Extension("DSN")
	require.False(t, ok, "shouldn't support DSN")
	require.True(t, c.SupportsAuth("PLAIN"))
	size, ok := c.MaxMessageSize()
	require.True(t, ok, "expected SIZE supported")
	require.Equal(t, int64(35651584), size)

	require.Error(t, c.Mail("user@gmail.com", nil), "MAIL should require authentication")

	require.Error(t, c.Verify("user1@gmail.com", nil), "first VRFY: expected no verification")
	err := c.Verify("user2@gmail.com>\r\nDATA\r\nAnother injected message body\r\n.\r\nQUIT\r\n", nil)
	require.ErrorIs(t, err, ErrRefused, "VRFY should have failed due to a message injection attempt")
	require.NoError(t, c.Verify("user2@gmail.com", nil))

	require.NoError(t, c.Auth(sasl.NewPlainClient("", "user", "pass")))

	require.Error(t, c.Rcpt("golang-nuts@googlegroups.com>\r\nDATA\r\nInjected message body\r\n.\r\nQUIT\r\n", nil),
		"RCPT should have failed due to a message injection attempt")
	require.Error(t, c.Mail("user@gmail.com>\r\nDATA\r\nAnother injected message body\r\n.\r\nQUIT\r\n", nil),
		"MAIL should have failed due to a message injection attempt")
	require.NoError(t, c.Mail("user@gmail.com", nil))
	require.NoError(t, c.Rcpt("golang-nuts@googlegroups.com", nil))
	// Lines end with \r\n, a stray \n would be a space.
	msg := crlf(`From: user@gmail.com
To: golang-nuts@googlegroups.com
Subject: Hooray for Go

Line 1
.Leading dot line .
Goodbye.`)
	w, err := c.Data()
	require.NoError(t, err)
	_, err = w.Write([]byte(msg))
	require.NoError(t, err)
	require.NoError(t, w.Close())
	require.NoError(t, c.Quit())

	require.Equal(t, crlf(basicClient), cmdbuf.String())
}

func TestBasic_smtp(t *testing.T) {
	// RFC 2034 says that enhanced codes *SHOULD* be included in errors,
	// this means it can be violated hence we need to handle last
	// case properly.
	c, _ := fakeClient(crlf(`220 mx.google.com at your service
250-mx.google.com at your service
250 ENHANCEDSTATUSCODES
500 5.0.0 Failing with enhanced code
500 Failing without enhanced code
500-5.0.0 Failing with multiline and enhanced code
500 5.0.0 ... still failing
`))

	require.NoError(t, c.greet())
	require.NoError(t, c.Hello())

	var smtpErr *deltasmtp.StatusError
	require.ErrorAs(t, c.Mail("whatever", nil), &smtpErr)
	require.Equal(t, 500, smtpErr.Code)
	require.Equal(t, deltasmtp.EnhancedCode{5, 0, 0}, smtpErr.EnhancedCode)
	require.Equal(t, "Failing with enhanced code", smtpErr.Lines[0])

	require.ErrorAs(t, c.Mail("whatever", nil), &smtpErr)
	require.Equal(t, 500, smtpErr.Code)
	require.Equal(t, "Failing without enhanced code", smtpErr.Lines[0])

	require.ErrorAs(t, c.Mail("whatever", nil), &smtpErr)
	require.Equal(t, 500, smtpErr.Code)
	require.Equal(t, []string{"Failing with multiline and enhanced code", "... still failing"}, smtpErr.Lines)
}

func TestClient_TooLongLine(t *testing.T) {
	// The reply line is longer than the default max line length (2000),
	// it is written in parts so the client reads it in parts too.
	faultyServer := []string{
		"220 mx.google.com at your service\r\n",
		"250 2.0.0 Kk\r\n",
		"500 5.0.0 ",
	}
	for range 53 {
		faultyServer = append(faultyServer, strings.Repeat("A", 40))
	}
	faultyServer = append(faultyServer, "\r\n", "250 2.0.0 Kk\r\n")

	// The pipe is used to avoid bufio.Reader reading the too long line ahead
	// of time and failing earlier than we expect.
	pr, pw := io.Pipe()

	go func() {
		for _, l := range faultyServer {
			_, err := pw.Write([]byte(l))
			assert.NoError(t, err)
		}
		assert.NoError(t, pw.Close())
	}()

	c := New()
	c.setConn(tester.NewFakeConnStream(pr, &bytes.Buffer{}))

	require.NoError(t, c.greet())
	require.NoError(t, c.Hello())
	require.ErrorIs(t, c.Mail("whatever", nil), deltasmtp.ErrTooLongLine)

	// The rest of the line is still unread, the connection is closed.
	require.False(t, c.Connected())
	require.ErrorIs(t, c.Mail("whatever", nil), ErrNotConnected)

	// A new connection on the same client isn't affected (the mailer reuses its client).
	c.setConn(tester.NewFakeConn("220 hello world\r\n250 hello\r\n250 2.1.0 OK\r\n", &bytes.Buffer{}))
	require.NoError(t, c.greet())
	require.NoError(t, c.Hello())
	require.NoError(t, c.Mail("whatever", nil))
}

var basicServer = `250 mx.google.com at your service
502 Unrecognized command.
250-mx.google.com at your service
250-SIZE 35651584
250-AUTH LOGIN PLAIN
250 8BITMIME
530 Authentication required
550 5.1.1 User unknown
252 Send some mail, I'll try my best
235 Accepted
250 Sender OK
250 Receiver OK
354 Go ahead
250 Data OK
221 OK
`

var basicClient = `HELO localhost
EHLO localhost
EHLO localhost
MAIL FROM:<user@gmail.com> BODY=8BITMIME
VRFY user1@gmail.com
VRFY user2@gmail.com
AUTH PLAIN AHVzZXIAcGFzcw==
MAIL FROM:<user@gmail.com> BODY=8BITMIME
RCPT TO:<golang-nuts@googlegroups.com>
DATA
From: user@gmail.com
To: golang-nuts@googlegroups.com
Subject: Hooray for Go

Line 1
..Leading dot line .
Goodbye.
.
QUIT
`

// EHLO succeeds, the extensions are available.
func TestClientHelloEhlo(t *testing.T) {
	c, wrote := fakeClient(crlf(`220 hello world
250-mx.google.com at your service
250-SIZE 35651584
250-AUTH LOGIN PLAIN
250 8BITMIME
221 OK
`))
	defer func() { _ = c.Close() }()

	require.NoError(t, c.greet())
	require.NoError(t, c.Hello())

	args, ok := c.Extension("aUtH")
	require.True(t, ok, "expected AUTH supported")
	require.Equal(t, "LOGIN PLAIN", args)
	_, ok = c.Extension("DSN")
	require.False(t, ok, "shouldn't support DSN")
	require.NoError(t, c.Quit())

	require.Equal(t, "EHLO localhost\r\nQUIT\r\n", wrote.String())
}

// EHLO is rejected, the client falls back to HELO without extensions.
func TestClientHelloHeloFallback(t *testing.T) {
	c, wrote := fakeClient(crlf(`220 hello world
502 EH?
250-mx.google.com at your service
250-SIZE 35651584
250-AUTH LOGIN PLAIN
250 8BITMIME
221 OK
`))
	defer func() { _ = c.Close() }()

	require.NoError(t, c.greet())
	require.NoError(t, c.Hello())

	_, ok := c.Extension("DSN")
	require.False(t, ok, "shouldn't support DSN")
	require.NoError(t, c.Quit())

	require.Equal(t, "EHLO localhost\r\nHELO localhost\r\nQUIT\r\n", wrote.String())
}

func TestHello(t *testing.T) {
	require.Len(t, helloClient, len(helloServer))

	for i := range helloServer {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			c, wrote := fakeClient(crlf(baseHelloServer + helloServer[i]))
			defer func() { _ = c.Close() }()

			c.cfg.localName = "customhost"

			require.NoError(t, c.greet())
			if i > 0 {
				require.NoError(t, c.Hello())
			}

			var err error
			switch i {
			case 0:
				c.cfg.localName = "customhost"
				err = c.Hello()
			case 1:
				err = c.StartTLS(nil, "fake.host")
				if err.Error() == "502 Not implemented" {
					err = nil
					_ = c.Quit()
				}
			case 2:
				err = c.Verify("test@example.com", nil)
			case 3:
				err = c.Auth(sasl.NewPlainClient("", "user", "pass"))
			case 4:
				err = c.Mail("test@example.com", nil)
			case 5:
				_, ok := c.Extension("feature")
				assert.False(t, ok, "expected FEATURE not to be supported")
			case 6:
				err = c.Reset()
			case 7:
				err = c.Quit()
			case 8:
				if err = c.Verify("test@example.com", nil); err != nil {
					c.cfg.localName = "customhost"
					err = c.Hello()
				}
			case 9:
				err = c.Noop()
			default:
				require.FailNow(t, "unhandled command")
			}

			assert.NoError(t, err)
			assert.Equal(t, crlf(baseHelloClient+helloClient[i]), wrote.String())
		})
	}
}

var baseHelloServer = `220 hello world
502 EH?
250-mx.google.com at your service
250 FEATURE
`

var helloServer = []string{
	"",
	"502 Not implemented\n",
	"250 User is valid\n",
	"235 Accepted\n",
	"250 Sender ok\n",
	"",
	"250 Reset ok\n",
	"221 Goodbye\n",
	"250 Sender ok\n",
	"250 ok\n",
}

var baseHelloClient = `EHLO customhost
HELO customhost
`

var helloClient = []string{
	"",
	"STARTTLS\nQUIT\n",
	"VRFY test@example.com\n",
	"AUTH PLAIN AHVzZXIAcGFzcw==\n",
	"MAIL FROM:<test@example.com>\n",
	"",
	"RSET\n",
	"QUIT\n",
	"VRFY test@example.com\n",
	"NOOP\n",
}

func TestHello_421Response(t *testing.T) {
	c, wrote := fakeClient("220 hello world\r\n421 Service not available, closing transmission channel\r\n")
	defer func() { _ = c.Close() }()

	require.NoError(t, c.greet())

	c.cfg.localName = "customhost"

	var status *deltasmtp.StatusError
	require.ErrorAs(t, c.Hello(), &status)
	require.Equal(t, 421, status.Code)
	require.Equal(t, "Service not available, closing transmission channel", status.Lines[0])
	require.Equal(t, "EHLO customhost\r\n", wrote.String())
}

func TestTLSConnState(t *testing.T) {
	keypair, err := tester.GenX509KeyPair("example.com")
	require.NoError(t, err)
	leaf, err := x509.ParseCertificate(keypair.Certificate[0])
	require.NoError(t, err)
	roots := x509.NewCertPool()
	roots.AddCert(leaf)

	for _, pipelining := range []bool{false, true} {
		t.Run(fmt.Sprintf("pipelining=%v", pipelining), func(t *testing.T) {
			f := &tester.FakeServer{
				Extensions: []string{"STARTTLS", "PIPELINING"},
				Handlers: map[string]tester.FakeHandler{"STARTTLS": func(s *tester.FakeSession, _ string) bool {
					s.Reply("220 Go ahead")
					s.StartTLS(&tls.Config{Certificates: []tls.Certificate{keypair}})
					return true
				}},
			}

			c := New(WithEnablePIPELINING(pipelining))
			require.NoError(t, c.Dial(context.Background(), f.Listen(t)))
			require.NoError(t, c.StartTLS(&tls.Config{ServerName: "example.com", RootCAs: roots}, ""))

			cs, ok := c.TLSConnectionState()
			require.True(t, ok)
			require.NotZero(t, cs.Version)
			require.True(t, cs.HandshakeComplete)

			require.NoError(t, c.Quit())
			if pipelining {
				require.NoError(t, c.QuitResponse())
			}
			require.Equal(t, []string{"EHLO localhost", "STARTTLS", "EHLO localhost", "QUIT"}, f.Commands())
		})
	}
}

// TestClientEhloCaseInsensitive checks that EHLO keywords are matched case-insensitively.
func TestClientEhloCaseInsensitive(t *testing.T) {
	c, _ := fakeClient("250-hello\r\n250-pipelining\r\n250 Size 100\r\n")
	require.NoError(t, c.ehlo(c.cfg.localName))
	require.True(t, c.PipeliningActive())
	size, ok := c.MaxMessageSize()
	require.True(t, ok)
	require.Equal(t, int64(100), size)
	_ = c.Close()
}

func TestClientDialControl(t *testing.T) {
	addr := (&tester.FakeServer{}).Listen(t)
	errRefused := errors.New("refused")
	var seen []string
	c := New(WithDialControl(func(_, address string, _ syscall.RawConn) error {
		seen = append(seen, address)
		return errRefused
	}))

	err := c.Dial(context.Background(), addr)
	require.ErrorIs(t, err, errRefused)

	err = c.DialTLS(context.Background(), &tls.Config{ServerName: "example.com"}, addr)
	require.ErrorIs(t, err, errRefused)

	require.Equal(t, []string{addr, addr}, seen)
}

func TestClientDialErrorCloses(t *testing.T) {
	reject := func(s *tester.FakeSession, _ string) bool { s.Reply("554 go away"); return true }

	for name, tc := range map[string]struct {
		server *tester.FakeServer
		opts   []Option
		err    string
	}{
		"invalid local name": {
			server: &tester.FakeServer{},
			opts:   []Option{WithLocalName("evil\r\nRCPT TO:<x@example.com>")},
			err:    "must not be empty or contain CR or LF",
		},
		"hello rejected": {
			server: &tester.FakeServer{Handlers: map[string]tester.FakeHandler{"EHLO": reject, "HELO": reject}},
			err:    "go away",
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := New(tc.opts...)
			require.ErrorContains(t, c.Dial(context.Background(), tc.server.Listen(t)), tc.err)
			require.False(t, c.Connected())
		})
	}
}

func TestClientDialClosesExisting(t *testing.T) {
	addr := (&tester.FakeServer{}).Listen(t)
	c := New()
	require.NoError(t, c.Dial(context.Background(), addr))
	first := c.session.conn

	// a failing dial must close the existing connection as well
	require.Error(t, c.Dial(context.Background(), "127.0.0.1:0"))
	require.False(t, c.Connected())
	_, err := first.Write([]byte("NOOP\r\n"))
	require.ErrorIs(t, err, net.ErrClosed)
}

// A failing dial must not report the server of a previous connection.
func TestClientDialResetsServerInfo(t *testing.T) {
	addr := (&tester.FakeServer{Extensions: []string{"PIPELINING"}}).Listen(t)
	c := New()
	require.NoError(t, c.Dial(context.Background(), addr))
	require.Equal(t, addr, c.ServerAddress())
	require.Equal(t, "fake", c.ServerName())
	_, ok := c.Extension("PIPELINING")
	require.True(t, ok)

	// kept after disconnect
	require.NoError(t, c.Close())
	require.Equal(t, addr, c.ServerAddress())
	require.Equal(t, "fake", c.ServerName())

	// the TCP dial fails
	require.Error(t, c.Dial(context.Background(), "127.0.0.1:0"))
	require.Empty(t, c.ServerAddress())
	require.Empty(t, c.ServerName())
	_, ok = c.Extension("PIPELINING")
	require.False(t, ok)

	// the TCP dial succeeds, but the greeting is rejected
	require.NoError(t, c.Dial(context.Background(), addr))
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		conn, err := l.Accept()
		if err == nil {
			_, _ = conn.Write([]byte("554 go away\r\n"))
			_ = conn.Close()
		}
	}()
	require.ErrorContains(t, c.Dial(context.Background(), l.Addr().String()), "go away")
	require.Equal(t, l.Addr().String(), c.ServerAddress())
	require.Empty(t, c.ServerName())
	_, ok = c.Extension("PIPELINING")
	require.False(t, ok)
}

func TestClientMaxResponseLines(t *testing.T) {
	ehlo := func(lines int) string {
		return strings.Repeat("250-EXT\r\n", lines-1) + "250 LAST\r\n"
	}

	defaultMaxResponseLines := DefaultConfig().maxResponseLines
	require.Equal(t, 512, defaultMaxResponseLines)

	t.Run("default", func(t *testing.T) {
		c, _ := fakeClient(ehlo(defaultMaxResponseLines + 1))
		require.ErrorIs(t, c.ehlo(c.cfg.localName), smtpreader.ErrTooManyResponseLines)

		c, _ = fakeClient(ehlo(defaultMaxResponseLines))
		require.NoError(t, c.ehlo(c.cfg.localName))
	})

	t.Run("configured", func(t *testing.T) {
		c, _ := fakeClient(ehlo(5), WithMaxResponseLines(4))
		require.ErrorIs(t, c.ehlo(c.cfg.localName), smtpreader.ErrTooManyResponseLines)
	})

	t.Run("disabled", func(t *testing.T) {
		c, _ := fakeClient(ehlo(10*defaultMaxResponseLines), WithMaxResponseLines(0))
		require.NoError(t, c.ehlo(c.cfg.localName))
	})
}

func TestClientPipeliningDefault(t *testing.T) {
	require.True(t, DefaultConfig().pipelining)
}

func TestClientBufferSizeDefaults(t *testing.T) {
	require.Equal(t, 4096, DefaultConfig().readerSize)
	require.Equal(t, 32<<10, DefaultConfig().writerSize)
}

func TestClientLineDefaults(t *testing.T) {
	require.Equal(t, 2000, DefaultConfig().maxLineLength)
	require.Equal(t, "localhost", DefaultConfig().localName)
}

// TestClientProtocolErrorCloses checks that the connection is closed if a reply
// can't be read completely. The rest of the reply would otherwise be read as the
// reply of the next command, every reply after that off by one.
func TestClientProtocolErrorCloses(t *testing.T) {
	// RFC 2034: the same enhanced code on every line of a reply
	const malformed = "550-5.1.1 first\r\n550 5.1.2 last\r\n"

	connect := func(t *testing.T, server string, opts ...Option) *Client {
		t.Helper()
		c, _ := fakeClient(server, opts...)
		require.NoError(t, c.ehlo(c.cfg.localName))
		return c
	}
	requireClosed := func(t *testing.T, c *Client, err error) {
		t.Helper()
		var protoErr textproto.ProtocolError
		require.ErrorAs(t, err, &protoErr)
		require.False(t, c.Connected())
	}

	t.Run("status reply keeps the connection", func(t *testing.T) {
		c := connect(t, "250 localhost\r\n550 5.1.1 unknown\r\n250 2.1.5 OK\r\n")

		var status *deltasmtp.StatusError
		require.ErrorAs(t, c.Rcpt("a@example.com", nil), &status)
		require.True(t, c.Connected())
		require.NoError(t, c.Rcpt("b@example.com", nil))
	})

	t.Run("malformed reply", func(t *testing.T) {
		c := connect(t, "250 localhost\r\n"+malformed+"250 2.1.5 OK\r\n")

		requireClosed(t, c, c.Rcpt("a@example.com", nil))
		require.ErrorIs(t, c.Rcpt("b@example.com", nil), ErrNotConnected)
	})

	t.Run("malformed reply with pipelining", func(t *testing.T) {
		c := connect(t, "250-localhost\r\n250 PIPELINING\r\n250 2.1.0 OK\r\n"+malformed+"354 go ahead\r\n",
			WithEnablePIPELINING(true))

		require.NoError(t, c.Mail("a@example.com", nil))
		require.NoError(t, c.Rcpt("b@example.com", nil))
		_, err := c.Data()
		require.ErrorIs(t, err, ErrContentPending)

		require.NoError(t, c.MailResponse())
		requireClosed(t, c, c.RcptResponse())
		_, err = c.DataResponse()
		require.ErrorIs(t, err, ErrNotConnected)
	})

	t.Run("malformed reply to a BDAT chunk", func(t *testing.T) {
		c := connect(t, "250-localhost\r\n250 CHUNKING\r\n"+malformed, WithChunkingBufferSize(0))

		w, err := c.Content(0)
		require.NoError(t, err)
		_, err = io.WriteString(w, "abc")
		requireClosed(t, c, err)
		require.ErrorIs(t, w.Close(), ErrNotConnected)
	})
}

// TestClient421Closes checks that a 421 reply closes the connection, the server closes
// it as well (RFC 5321 section 3.8), also if any code is expected.
func TestClient421Closes(t *testing.T) {
	for _, expect := range []int{250, 0} { // 0 expects any code
		f := &tester.FakeServer{Handlers: map[string]tester.FakeHandler{
			"NOOP": func(s *tester.FakeSession, _ string) bool {
				s.Reply("421 4.3.2 shutting down")
				return true // a misbehaving server keeps it open
			},
		}}
		c := New()
		require.NoError(t, c.Dial(context.Background(), f.Listen(t)))

		err := c.cmdValid(pipeliningTypeForbidden, expect, "NOOP")
		if expect != 0 {
			require.ErrorContains(t, err, "421 4.3.2")
		}
		require.False(t, c.Connected())
	}
}

// TestClientRequireTLS sends the REQUIRETLS parameter after STARTTLS (RFC 8689).
func TestClientRequireTLS(t *testing.T) {
	keypair, err := tester.GenX509KeyPair("example.com")
	require.NoError(t, err)
	f := &tester.FakeServer{
		Extensions: []string{"STARTTLS", "REQUIRETLS"},
		Handlers: map[string]tester.FakeHandler{"STARTTLS": func(s *tester.FakeSession, _ string) bool {
			s.Reply("220 Go ahead")
			s.StartTLS(&tls.Config{Certificates: []tls.Certificate{keypair}})
			return true
		}},
	}

	c := New()
	require.NoError(t, c.Dial(context.Background(), f.Listen(t)))
	require.ErrorIs(t, c.Mail("a@example.org", &deltasmtp.MailOptions{RequireTLS: true}), ErrRefused)
	require.NoError(t, c.StartTLS(&tls.Config{InsecureSkipVerify: true}, ""))
	require.NoError(t, c.Mail("a@example.org", &deltasmtp.MailOptions{RequireTLS: true}))
	require.NoError(t, c.Quit())
	require.Contains(t, f.Commands(), "MAIL FROM:<a@example.org> REQUIRETLS")
}
