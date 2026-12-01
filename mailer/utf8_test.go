package mailer

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/deltasmtp/server"
	"github.com/uponusolutions/deltasmtp/tester/testserver"
)

// utf8Server starts a server supporting SMTPUTF8, the flag reports whether
// the last MAIL had the parameter.
func utf8Server(t *testing.T) (string, *atomic.Bool) {
	t.Helper()

	var utf8 atomic.Bool
	be := testserver.NewBackend()
	be.Mail = func(_ context.Context, _ string, opts *deltasmtp.MailOptions) error {
		utf8.Store(opts.SMTPUTF8)
		return nil
	}
	s := testserver.Standard(serverBase, server.WithBackend(be), server.WithEnableSMTPUTF8(true))
	l, err := s.Listen()
	require.NoError(t, err)
	go func() { _ = s.Serve(context.Background(), l) }()
	t.Cleanup(func() { _ = s.Close() })

	return l.Addr().String(), &utf8
}

func TestSendAutoUTF8(t *testing.T) {
	address, utf8 := utf8Server(t)

	tests := []struct {
		name string
		from string
		rcpt string
	}{
		{name: "ascii", from: "a@example.org", rcpt: "b@example.org"},
		{name: "utf8 from", from: "jösé@example.org", rcpt: "b@example.org"},
		{name: "utf8 rcpt", from: "a@example.org", rcpt: "jösé@example.org"},
	}

	c := New(withTestServer(address))
	t.Cleanup(func() { _ = c.Terminate() })

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, err := c.SendAdvanced(t.Context(), tt.from, deltasmtp.MailOptions{}, []string{tt.rcpt}, nil,
				"Subject: äöü\r\n\r\nbody\r\n")
			_, failures := unpack(res)
			require.NoError(t, err)
			require.Empty(t, failures)
			assert.True(t, utf8.Load())
		})
	}
}

// TestSendUTF8Unsupported checks that a server without SMTPUTF8 rejects non-ASCII addresses.
func TestSendUTF8Unsupported(t *testing.T) {
	// addr[0] doesn't support SMTPUTF8.
	c := New(withTestServer(addr[0]))
	t.Cleanup(func() { _ = c.Terminate() })

	msg := "Subject: a\r\n\r\nbody\r\n"

	res, err := c.Send(t.Context(), "alice@internal.com", []string{"bob@external.com"}, msg)
	_, failures := unpack(res)
	require.NoError(t, err)
	require.Empty(t, failures)

	_, err = c.Send(t.Context(), "jösé@internal.com", []string{"bob@external.com"}, msg)
	require.ErrorContains(t, err, "550 5.6.7")

	res, err = c.Send(t.Context(), "alice@internal.com",
		[]string{"bob@external.com", "jösé@external.com"}, msg)
	_, failures = unpack(res)
	require.NoError(t, err)
	require.Len(t, failures, 1)
	assert.Equal(t, []string{"jösé@external.com"}, failures[0].Rcpts)
	require.ErrorContains(t, failures[0].Error, "5.6.7")
}

// TestVerifyUTF8Unsupported checks that a server without SMTPUTF8 rejects a non-ASCII VRFY.
func TestVerifyUTF8Unsupported(t *testing.T) {
	// addr[0] doesn't support SMTPUTF8.
	c := New(withTestServer(addr[0]))
	t.Cleanup(func() { _ = c.Terminate() })
	v, err := c.Verifier(VerifyVrfy, "")
	require.NoError(t, err)

	// 252 without SMTPUTF8.
	require.NoError(t, v.Verify(t.Context(), "bob@external.com"))
	require.ErrorContains(t, v.Verify(t.Context(), "jösé@external.com"), "550 5.6.8")
	assert.True(t, v.Active())
}

// A server without SMTPUTF8 gets an internationalized domain as A-labels, with
// SMTPUTF8 the addresses are sent unchanged.
func TestSendIDN(t *testing.T) {
	for _, tc := range []struct {
		utf8       bool
		from, rcpt string
	}{
		{false, "alice@xn--bcher-kva.de", "bob@xn--mller-kva.de"},
		{true, "alice@bücher.de", "bob@müller.de"},
	} {
		var from, rcpt atomic.Value
		be := testserver.NewBackend()
		be.Mail = func(_ context.Context, f string, _ *deltasmtp.MailOptions) error {
			from.Store(f)
			return nil
		}
		be.Rcpt = func(_ context.Context, r string, _ *deltasmtp.RcptOptions) error {
			rcpt.Store(r)
			return nil
		}
		s := testserver.Standard(serverBase, server.WithBackend(be), server.WithEnableSMTPUTF8(tc.utf8))
		l, err := s.Listen()
		require.NoError(t, err)
		go func() { _ = s.Serve(context.Background(), l) }()
		t.Cleanup(func() { _ = s.Close() })

		c := New(withTestServer(l.Addr().String()))
		t.Cleanup(func() { _ = c.Terminate() })
		res, err := c.Send(t.Context(), "alice@bücher.de", []string{"bob@müller.de"}, "Subject: a\r\n\r\nbody\r\n")
		require.NoError(t, err)
		require.NoError(t, res.Err())
		assert.Equal(t, tc.from, from.Load())
		assert.Equal(t, tc.rcpt, rcpt.Load())
	}
}
