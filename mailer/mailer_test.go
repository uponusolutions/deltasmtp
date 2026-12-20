package mailer

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/deltasmtp/server"
	"github.com/uponusolutions/deltasmtp/tester"
	"github.com/uponusolutions/deltasmtp/tester/testserver"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/uponusolutions/deltasmtp/client"
)

// backend rejects every recipient whose local part starts with "notfound",
// naming the address in the reply so tests can tell the rejections apart.
var backend = testserver.Backend{
	Mails: sync.Map{},
	Rcpt: func(_ context.Context, to string, _ *deltasmtp.RcptOptions) error {
		if strings.HasPrefix(to, "notfound") {
			return deltasmtp.NewStatus(550, deltasmtp.EnhancedCode{}, "not found "+to).Err()
		}
		return nil
	},
}

// testCert secures the test servers via STARTTLS, testRoots trusts it.
var testCert, testRoots = func() (tls.Certificate, *x509.CertPool) {
	cert, err := tester.GenX509KeyPair("localhost")
	if err != nil {
		panic(err)
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		panic(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(leaf)
	return cert, roots
}()

// withTestServer sets the server addresses and trusts the test certificate.
func withTestServer(addrs ...string) Option {
	return func(c *Config) {
		WithServerAddresses(addrs...)(c)
		WithTLSConfig(&tls.Config{ServerName: "localhost", RootCAs: testRoots})(c)
	}
}

// serverBase is the base option of every test server: TLS with the test
// certificate and no logging (every closed connection would be logged).
var serverBase server.Option = func(s *server.Server) {
	server.WithTLSConfig(&tls.Config{Certificates: []tls.Certificate{testCert}})(s)
	server.WithLogger(slog.New(slog.DiscardHandler))(s)
}

var s = []*server.Server{
	testserver.Standard(
		serverBase,
		server.WithBackend(&backend),
		server.WithEnableCHUNKING(false),
		server.WithMaxRecipients(1000),
	),
	testserver.Standard(
		serverBase,
		server.WithBackend(&backend),
		server.WithWriterSize(1),
		server.WithReaderSize(1),
		server.WithEnableCHUNKING(false),
		server.WithMaxRecipients(1000),
	),
	testserver.Standard(
		serverBase,
		server.WithBackend(&backend),
		server.WithEnableCHUNKING(true),
		server.WithMaxRecipients(0),
	),
}

var addr []string

func TestMain(m *testing.M) {
	addr = make([]string, len(s))

	for i, sc := range s {
		listen, err := sc.Listen()
		if err != nil {
			slog.Error("error listen server", slog.Any("error", err))
		}
		addr[i] = listen.Addr().String()
		go func() {
			if err := sc.Serve(context.Background(), listen); err != nil {
				log.Printf("smtp server response %s", err)
			}
		}()
	}

	m.Run()

	for _, sc := range s {
		if err := sc.Close(); err != nil {
			slog.Error("error closing server", "err", err)
		}
	}
}

func TestClient_DisconnectTwicePipeline(t *testing.T) {
	c := New(withTestServer(addr[0]), WithBasic(client.WithEnablePIPELINING(true)))
	require.NoError(t, c.Connect(t.Context()))
	require.NoError(t, c.Terminate())
	require.NoError(t, c.Disconnect())
}

func TestClient_DialerControl(t *testing.T) {
	errRefused := errors.New("refused")
	var seen []string
	c := New(withTestServer(addr[0]), WithBasic(client.WithDialer((&net.Dialer{
		Control: func(_, address string, _ syscall.RawConn) error {
			seen = append(seen, address)
			return errRefused
		},
	}).DialContext)))

	require.ErrorIs(t, c.Connect(t.Context()), errRefused)
	// The server listens on all interfaces, its address may be tried in more than one family.
	require.NotEmpty(t, seen)

	c = New(withTestServer(addr[0]), WithBasic(client.WithDialer((&net.Dialer{
		Control: func(string, string, syscall.RawConn) error { return nil },
	}).DialContext)))
	require.NoError(t, c.Connect(t.Context()))
	require.NoError(t, c.Disconnect())
}

func TestClient_ChunkingErrors(t *testing.T) {
	c := New(withTestServer(addr[0]))
	require.NotNil(t, c)

	require.NoError(t, c.Connect(context.Background()))
	defer func() {
		assert.NoError(t, c.Terminate())

		// Calling again must be ok.
		assert.NoError(t, c.Disconnect())
	}()

	// server doesn't support chunking
	_, err := c.client.Bdat(0)
	require.ErrorContains(t, err, "doesn't support chunking")

	assert.NoError(t, c.Disconnect())

	c = New(withTestServer(addr[0]), WithBasic(client.WithEnableCHUNKING(false)))
	require.NotNil(t, c)

	require.NoError(t, c.Connect(context.Background()))

	// client chunking is disabled
	_, err = c.client.Bdat(0)
	require.ErrorContains(t, err, "chunking is disabled")

	assert.NoError(t, c.Disconnect())
}

func TestClient_SendMailAutoconnect(t *testing.T) {
	c := New(withTestServer(addr[0]))
	require.NotNil(t, c)

	defer func() {
		assert.NoError(t, c.Terminate())

		// Calling again must be ok.
		assert.NoError(t, c.Disconnect())
	}()

	data := []byte("Hello World!")
	from := "alice@internal.com"
	recipients := []string{"Bob@external.com", "mal@external.com"}

	_, err := c.Send(context.Background(), from, recipients, data)
	require.NoError(t, err)

	// Lookup email.
	m, found := testserver.GetBackend(s[0]).Load(from, recipients)
	assert.True(t, found)

	t.Logf("Found %t, mail %+v\n", found, m)
}

func TestClient_SendMail(t *testing.T) {
	for i, sa := range addr {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			basic := WithBasic(client.WithEnablePIPELINING(false))
			if i == 1 {
				basic = WithBasic(client.WithReaderSize(1), client.WithWriterSize(1), client.WithEnablePIPELINING(true))
			}

			c := New(withTestServer(sa), basic)
			require.NotNil(t, c)

			require.NoError(t, c.Connect(context.Background()))
			defer func() {
				assert.NoError(t, c.Terminate())

				// Calling again must be ok.
				assert.NoError(t, c.Disconnect())
			}()

			data := []byte("Hello World!")
			from := "alice@internal.com"
			recipients := []string{"Bob@external.com", "mal@external.com"}

			_, err := c.Send(context.Background(), from, recipients, data)
			require.NoError(t, err)

			// Lookup email.
			m, found := testserver.GetBackend(s[0]).Load(from, recipients)
			assert.True(t, found)

			t.Logf("Found %t, mail %+v\n", found, m)
		})
	}
}

func TestClient_SendMailDirect(t *testing.T) {
	data := []byte("Hello World!")
	from := "alice@internal.com"
	recipients := []string{"Bob@external.com", "mal@external.com"}

	_, err := Send(
		context.Background(),
		from,
		recipients,
		data,
		withTestServer(addr[0]),
		WithBasic(client.WithEnablePIPELINING(false)),
	)
	require.NoError(t, err)

	// Lookup email.
	m, found := testserver.GetBackend(s[0]).Load(from, recipients)
	assert.True(t, found)

	t.Logf("Found %t, mail %+v\n", found, m)
}

func TestClient_SendMailDirectPipelining(t *testing.T) {
	data := []byte("Hello World!")
	from := "alice@internal.com"
	recipients := []string{"Bob@external.com", "mal@external.com"}

	_, err := Send(
		context.Background(),
		from,
		recipients,
		data,
		withTestServer(addr[0]),
		WithBasic(client.WithEnablePIPELINING(true)),
	)
	require.NoError(t, err)

	// Lookup email.
	m, found := testserver.GetBackend(s[0]).Load(from, recipients)
	assert.True(t, found)

	t.Logf("Found %t, mail %+v\n", found, m)
}

func makeEmails(x int) []string {
	emails := make([]string, x)
	for i := range emails {
		emails[i] = fmt.Sprintf("%d@external.com", i)
	}
	return emails
}

// This tries to test if the pipelining limits writing to prevent congestion if all buffers are filled up.
func TestClient_SendMailDirectManyRcptsPipelining(t *testing.T) {
	data := []byte("Hello World!")
	from := "alice@internal.com"

	// enough recipients to fill up the tcp buffer
	recipients := makeEmails(150000)

	_, err := Send(
		context.Background(),
		from,
		recipients,
		data,
		withTestServer(addr[2]),
		WithBasic(client.WithEnablePIPELINING(true)),
		WithMaxRecipients(0),
	)
	require.NoError(t, err)

	// Lookup email.
	m, found := testserver.GetBackend(s[0]).Load(from, recipients)
	require.True(t, found)
	require.Equal(t, recipients, m.Recipients)
}

func TestClient_SendMailRcptMaxSplitsTransactions(t *testing.T) {
	for i, sa := range addr[:2] {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			data := []byte("Hello World!")
			from := "alice@internal.com"
			recipients := makeEmails(1001)

			basic := WithBasic(client.WithEnablePIPELINING(true))
			if i == 1 {
				basic = WithBasic(client.WithReaderSize(1), client.WithWriterSize(1), client.WithEnablePIPELINING(true))
			}

			res, err := Send(
				context.Background(),
				from,
				recipients,
				data,
				withTestServer(sa),
				basic,
			)
			require.NoError(t, err)
			// RCPTMAX=1000 splits the recipients into two transactions.
			require.Empty(t, res.Failures)
			require.Len(t, res.Responses, 2)
			assert.Equal(t, recipients[:1000], res.Responses[0].Rcpts)
			assert.Equal(t, recipients[1000:], res.Responses[1].Rcpts)

			be := testserver.GetBackend(s[i])
			for _, rcpts := range [][]string{recipients[:1000], recipients[1000:]} {
				_, found := be.Load(from, rcpts)
				require.True(t, found)
			}
		})
	}
}

func TestClient_SendMail_MultipleAddresses(t *testing.T) {
	c := New(withTestServer(addr[0], "0.0.0.0")) // second is invalid
	require.NotNil(t, c)

	require.Empty(t, c.ServerAddress())
	require.NoError(t, c.Connect(context.Background()))
	require.Equal(t, addr[0], c.ServerAddress())
	require.Equal(t, "localhost", c.ServerName())
	require.NoError(t, c.Terminate())
	require.Equal(t, addr[0], c.ServerAddress())
	require.Equal(t, "localhost", c.ServerName())

	c = New(withTestServer("0.0.0.0", addr[0])) // second is invalid
	require.NotNil(t, c)

	require.Empty(t, c.ServerAddress())
	require.NoError(t, c.Connect(context.Background()))
	require.Equal(t, addr[0], c.ServerAddress())
	require.Equal(t, "localhost", c.ServerName())
	require.NoError(t, c.Terminate())
	require.Equal(t, addr[0], c.ServerAddress())
	require.Equal(t, "localhost", c.ServerName())
}

func TestClient_SendMailUTF8Force(t *testing.T) {
	c := New(withTestServer(addr[0]))
	require.NotNil(t, c)

	require.NoError(t, c.Connect(context.Background()))
	defer func() {
		assert.NoError(t, c.Terminate())

		// Calling again must be ok.
		assert.NoError(t, c.Disconnect())
	}()

	data := []byte("Hello World!")
	from := "alice@internal.com"
	recipients := []string{"Bob@external.com", "mal@external.com"}

	_, err := c.SendAdvanced(
		context.Background(),
		from,
		deltasmtp.MailOptions{SMTPUTF8: true},
		recipients,
		nil,
		data,
	)
	require.ErrorContains(t, err, "server does not support SMTPUTF8")
}

func TestClient_InvalidLocalName(t *testing.T) {
	c := New(withTestServer(addr[0]), WithBasic(
		client.WithLocalName("hostinjection>\n\rDATA\r\nInjected message body\r\n.\r\nQUIT\r\n")),
	)
	require.NotNil(t, c)
	require.ErrorContains(t, c.Connect(context.Background()), "smtp: the local name must not be empty or contain CR or LF")
}

func TestClient_Client(t *testing.T) {
	c := New(withTestServer(addr[0]))
	require.NotNil(t, c)
	require.NotNil(t, c.Client())
}

func TestClient_Send(t *testing.T) {
	c := New(withTestServer(addr[0]))
	require.NotNil(t, c)

	require.NoError(t, c.Connect(context.Background()))
	defer func() {
		assert.NoError(t, c.Terminate())

		// Calling again must be ok.
		assert.NoError(t, c.Disconnect())
	}()

	data := []byte("All your base are belong to us.")
	from := "alice1@internal.com"
	recipients := []string{"Bob1@external.com", "mal1@external.com"}

	_, err := c.Send(context.Background(), from, recipients, data)
	require.NoError(t, err)

	// Lookup email.
	m, found := testserver.GetBackend(s[0]).Load(from, recipients)
	assert.True(t, found)

	t.Logf("Found %t, mail %+v\n", found, m)
}

var (
	address    = "" // ends with .mail.protection.outlook.com:25
	priv       = ``
	certs      = ``
	eml        = ``
	from       = ""
	recipients = []string{}
)

func TestClient_SendMicrosoft(t *testing.T) {
	t.Skip()
	cert, err := tls.X509KeyPair([]byte(certs), []byte(priv))
	require.NoError(t, err)

	c := New(WithServerAddresses(address), WithTLSConfig(&tls.Config{
		Certificates: []tls.Certificate{cert},
	}), WithSecurity(SecurityTLS))
	require.NotNil(t, c)

	require.NoError(t, c.Connect(context.Background()))
	defer func() {
		assert.NoError(t, c.Terminate())
		assert.NoError(t, c.Disconnect())
	}()

	_, err = c.Send(context.Background(), from, recipients, eml)
	require.NoError(t, err)
}

func TestSendAdvancedSize(t *testing.T) {
	var size atomic.Int64
	be := testserver.NewBackend()
	be.Mail = func(_ context.Context, _ string, opts *deltasmtp.MailOptions) error {
		size.Store(opts.Size)
		return nil
	}
	srv := testserver.Standard(serverBase, server.WithBackend(be))
	l, err := srv.Listen()
	require.NoError(t, err)
	go func() { _ = srv.Serve(context.Background(), l) }()
	t.Cleanup(func() { _ = srv.Close() })

	c := New(withTestServer(l.Addr().String()))
	t.Cleanup(func() { _ = c.Terminate() })

	msg := "Subject: a\r\n\r\nbody\r\n"
	send := func(opts deltasmtp.MailOptions) {
		_, err := c.SendAdvanced(t.Context(), "a@example.org", opts, []string{"b@example.org"}, nil,
			msg)
		require.NoError(t, err)
	}

	// Taken from in if not set.
	send(deltasmtp.MailOptions{})
	assert.Equal(t, int64(len(msg)), size.Load())

	send(deltasmtp.MailOptions{Size: 99})
	assert.Equal(t, int64(99), size.Load())
}

// unpack returns the status of the last response and the failures of res.
func unpack(res Report) (*deltasmtp.Status, deltasmtp.Failures) {
	if len(res.Responses) == 0 {
		return nil, res.Failures
	}
	return res.Responses[len(res.Responses)-1].Status, res.Failures
}

// SendAdvanced refuses more recipient options than recipients before
// connecting: the slices are parallel, the options wouldn't match.
func TestSendAdvancedTooManyOptions(t *testing.T) {
	c := New() // no server address, it must not connect
	_, err := c.SendAdvanced(t.Context(), "a@example.org", deltasmtp.MailOptions{}, []string{"b@example.org"},
		[]*deltasmtp.RcptOptions{nil, nil}, "Subject: x\r\n\r\nx\r\n")
	require.EqualError(t, err, "more recipient options than recipients")
}

// Without recipients Send and Mailer.Send return ErrNoRecipients, nothing is
// sent: also with server addresses, where Send used to report success.
func TestSendNoRecipients(t *testing.T) {
	res, err := Send(t.Context(), "a@example.org", nil, "Subject: x\r\n\r\nx\r\n", WithServerAddresses("127.0.0.1:1"))
	require.ErrorIs(t, err, ErrNoRecipients)
	require.Empty(t, res.Failures)
	_, err = New().Send(t.Context(), "a@example.org", []string{}, "Subject: x\r\n\r\nx\r\n")
	require.ErrorIs(t, err, ErrNoRecipients)
}
