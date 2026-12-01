package mailer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/deltasmtp/client"
	"github.com/uponusolutions/deltasmtp/tester"
	"github.com/uponusolutions/deltasmtp/tester/testserver"
)

const ctxTestMsg = "Subject: a\r\n\r\nbody\r\n"

// A done context starts no transaction, also on an existing connection.
func TestSendContextDoneConnected(t *testing.T) {
	be := testserver.NewBackend()
	addr := startServer(t, be)
	m := New(withTestServer(addr))
	require.NoError(t, m.Connect(t.Context()))
	t.Cleanup(func() { _ = m.Disconnect() })

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	res, err := m.Send(ctx, "alice@internal.com", []string{"bob@x.org"}, ctxTestMsg)
	require.ErrorIs(t, err, context.Canceled)
	require.Len(t, res.Failures, 1)
	assertNoMail(t, be)
	assert.True(t, m.Connected(), "no command was interrupted")
}

// A context done during a transaction interrupts it at once, not after the
// command timeout, and closes the connection.
func TestSendContextCancelledDuringTransaction(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	be := testserver.NewBackend()
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	be.Rcpt = func(context.Context, string, *deltasmtp.RcptOptions) error {
		cancel()
		<-release // the reply is delayed until the test ends
		return nil
	}
	addr := startServer(t, be)
	m := New(withTestServer(addr))

	start := time.Now()
	_, err := m.Send(ctx, "alice@internal.com", []string{"bob@x.org"}, ctxTestMsg)
	require.ErrorIs(t, err, context.Canceled)
	assert.Less(t, time.Since(start), 5*time.Second)
	assert.False(t, m.Connected())
	assertNoMail(t, be)
}

// The Verifier stops at a done context as well, an interrupted command ends it.
func TestVerifierContextCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	be := testserver.NewBackend()
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	be.Rcpt = func(context.Context, string, *deltasmtp.RcptOptions) error {
		cancel()
		<-release
		return nil
	}
	addr := startServer(t, be)
	m := New(withTestServer(addr))
	v, err := m.Verifier(VerifyRcpt, "alice@internal.com")
	require.NoError(t, err)

	require.ErrorIs(t, v.Verify(ctx, "bob@x.org"), context.Canceled)
	assert.False(t, v.Active())
	assert.False(t, m.Connected())
}

func assertNoMail(t *testing.T, be *testserver.Backend) {
	t.Helper()
	_, ok := be.Load("alice@internal.com", []string{"bob@x.org"})
	assert.False(t, ok, "the mail was delivered")
}

// recordingDNS answers every lookup with "not found" and records the names.
type recordingDNS struct{ names []string }

func (d *recordingDNS) LookupMX(_ context.Context, name string) ([]*net.MX, error) {
	d.names = append(d.names, name)
	return nil, &net.DNSError{Name: name, IsNotFound: true}
}

func (*recordingDNS) LookupHost(_ context.Context, host string) ([]string, error) {
	return nil, &net.DNSError{Name: host, IsNotFound: true}
}

// Send and Verify look up the MX servers with the DNS of WithDNS.
func TestWithDNS(t *testing.T) {
	assert.Nil(t, DefaultConfig().extra.dns) // net.DefaultResolver

	dns := &recordingDNS{}
	res, err := Send(t.Context(), "alice@internal.com", []string{"bob@x.example"}, ctxTestMsg, WithDNS(dns))
	require.NoError(t, err)
	require.Len(t, res.Failures, 1)
	assert.ErrorContains(t, res.Failures[0].Error, "no mail server found for x.example")

	_, err = Verify(t.Context(), VerifyRcpt, "alice@internal.com", []string{"carol@y.example"}, WithDNS(dns))
	require.NoError(t, err)
	assert.Equal(t, []string{"x.example", "y.example"}, dns.names)
}

// stallingServer never greets, or with greet it greets, offers STARTTLS in the
// EHLO reply and then never answers STARTTLS.
func stallingServer(t *testing.T, greet bool) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { _ = conn.Close() })
			if !greet {
				continue
			}
			go func() {
				_, _ = io.WriteString(conn, "220 stall ESMTP\r\n")
				buf := make([]byte, 512)
				if _, err := conn.Read(buf); err != nil { // EHLO
					return
				}
				_, _ = io.WriteString(conn, "250-stall\r\n250 STARTTLS\r\n")
				_, _ = conn.Read(buf) // STARTTLS, never answered
			}()
		}
	}()
	return l.Addr().String()
}

// The connection setup is bound to ctx: a server that never greets, or never
// answers STARTTLS, doesn't block Send until the command timeout.
func TestSendContextDuringConnect(t *testing.T) {
	for _, greet := range []bool{false, true} {
		t.Run(fmt.Sprintf("greet=%v", greet), func(t *testing.T) {
			addr := stallingServer(t, greet)
			ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
			defer cancel()
			m := New(withTestServer(addr), WithBasic(client.WithCommandTimeout(time.Minute)))

			start := time.Now()
			res, err := m.Send(ctx, "alice@internal.com", []string{"bob@x.org"}, ctxTestMsg)
			require.ErrorIs(t, err, context.DeadlineExceeded)
			assert.Less(t, time.Since(start), 10*time.Second)
			require.Len(t, res.Failures, 1)
			assert.True(t, res.Failures[0].Temporary())
			assert.False(t, m.Connected())
		})
	}
}

// A message function returning a nil reader fails the recipients instead of
// sending an empty message.
func TestSendNilReader(t *testing.T) {
	be := testserver.NewBackend()
	addr := startServer(t, be)
	m := New(withTestServer(addr))
	t.Cleanup(func() { _ = m.Disconnect() })

	_, err := m.Send(t.Context(), "alice@internal.com", []string{"bob@x.org"}, func() io.Reader { return nil })
	require.ErrorIs(t, err, errNilReader)
	_, err = m.Send(t.Context(), "alice@internal.com", []string{"bob@x.org"},
		func() (io.ReadCloser, error) { return nil, nil })
	require.ErrorIs(t, err, errNilReader)
	assertNoMail(t, be)
}

// splitDNS resolves good.example and fails the lookup of bad.example.
type splitDNS struct{}

var errDNSTimeout = &net.DNSError{Err: "timeout", Name: "bad.example", IsTimeout: true}

func (splitDNS) LookupMX(_ context.Context, name string) ([]*net.MX, error) {
	if name == "bad.example" {
		return nil, errDNSTimeout
	}
	return []*net.MX{{Host: "192.0.2.1", Pref: 1}}, nil // TEST-NET, no lookup when dialing
}

func (splitDNS) LookupHost(context.Context, string) ([]string, error) {
	return nil, &net.DNSError{IsNotFound: true}
}

// A failed MX lookup of one domain fails only its recipients, temporarily, the
// others are still sent (here stopped by the dial control).
func TestSendDNSErrorOnlyFailsItsDomain(t *testing.T) {
	errDialed := errors.New("dialed")
	dialed := WithBasic(client.WithDialControl(func(string, string, syscall.RawConn) error { return errDialed }))

	res, err := Send(t.Context(), "alice@internal.com", []string{"bob@good.example", "carol@bad.example"},
		ctxTestMsg, WithDNS(splitDNS{}), dialed)
	require.ErrorIs(t, err, errDNSTimeout)
	require.Len(t, res.Failures, 2)
	byRcpt := map[string]deltasmtp.Failure{}
	for _, f := range res.Failures {
		byRcpt[f.Rcpts[0]] = f
	}
	assert.ErrorIs(t, byRcpt["carol@bad.example"].Error, errDNSTimeout)
	assert.True(t, byRcpt["carol@bad.example"].Temporary())
	assert.ErrorIs(t, byRcpt["bob@good.example"].Error, errDialed, "the resolved domain was attempted")
}

// A server dropping the idle connection without a 421 (timeout, restart) or
// resetting it (firewall, load balancer): the next Send on the reused Mailer
// reconnects instead of failing once. With pipelining MAIL and RCPT are
// buffered, a reset fails the first write only at DATA, before the reply to
// MAIL is read.
func TestSendReconnectsDroppedConnection(t *testing.T) {
	for _, pipelining := range []bool{false, true} {
		for _, reset := range []bool{false, true} {
			t.Run(fmt.Sprintf("pipelining=%v/reset=%v", pipelining, reset), func(t *testing.T) {
				f := &tester.FakeServer{
					Extensions: []string{"PIPELINING"},
					Handlers: map[string]tester.FakeHandler{
						"DATA": func(s *tester.FakeSession, _ string) bool {
							s.Reply("354 go ahead")
							if err := s.ReadMessage(); err != nil {
								return false
							}
							s.Reply("250 queued")
							if reset {
								s.Abort()
							}
							return false // dropped after the message, without 421
						},
					},
				}
				m := New(WithServerAddresses(f.Listen(t)), WithSecurity(SecurityPlain),
					WithBasic(client.WithEnablePIPELINING(pipelining)))
				t.Cleanup(func() { _ = m.Terminate() })

				for range 3 {
					res, err := m.Send(t.Context(), "alice@internal.com", []string{"bob@x.org"}, ctxTestMsg)
					require.NoError(t, err)
					require.Empty(t, res.Failures)
					require.Len(t, res.Responses, 1)
					time.Sleep(10 * time.Millisecond) // the server closed the connection before the next Send
				}
			})
		}
	}
}

// A connection without a MAIL yet (opened by Connect, or used by a VRFY
// Verifier) that the server dropped while idle is renewed by the next Send as
// well, not failed with EOF. A freshly dialed connection failing its first MAIL
// isn't renewed: the next test.
func TestSendReconnectsDroppedConnectionWithoutMail(t *testing.T) {
	for _, mode := range []string{"connect", "vrfy"} {
		t.Run(mode, func(t *testing.T) {
			var conns atomic.Int32
			f := &tester.FakeServer{Handlers: map[string]tester.FakeHandler{
				"EHLO": func(s *tester.FakeSession, _ string) bool {
					first := conns.Add(1) == 1
					s.Reply("250 fake")
					// With Connect the first connection is dropped after EHLO, without 421.
					return mode != "connect" || !first
				},
				"VRFY": func(s *tester.FakeSession, _ string) bool {
					s.Reply("252 2.5.0 not verified")
					return false // dropped after VRFY, without 421
				},
			}}
			m := New(WithServerAddresses(f.Listen(t)), WithSecurity(SecurityPlain))
			t.Cleanup(func() { _ = m.Terminate() })

			if mode == "connect" {
				require.NoError(t, m.Connect(t.Context()))
			} else {
				v, err := m.Verifier(VerifyVrfy, "")
				require.NoError(t, err)
				require.NoError(t, v.Verify(t.Context(), "bob@x.org"))
				require.NoError(t, v.End())
			}
			time.Sleep(10 * time.Millisecond) // the server closed the connection

			res, err := m.Send(t.Context(), "alice@internal.com", []string{"bob@x.org"}, ctxTestMsg)
			require.NoError(t, err)
			require.Empty(t, res.Failures)
			require.Len(t, res.Responses, 1)
			assert.Equal(t, int32(2), conns.Load())
		})
	}
}

// A freshly dialed connection answering 421 to its first MAIL fails the send,
// it isn't dialed again and again.
func TestSendFresh421NotRenewed(t *testing.T) {
	var conns atomic.Int32
	f := &tester.FakeServer{Handlers: map[string]tester.FakeHandler{
		"EHLO": func(s *tester.FakeSession, _ string) bool {
			conns.Add(1)
			s.Reply("250 fake")
			return true
		},
		"MAIL": func(s *tester.FakeSession, _ string) bool {
			s.Reply("421 4.7.0 try again later")
			return false
		},
	}}
	m := New(WithServerAddresses(f.Listen(t)), WithSecurity(SecurityPlain))
	t.Cleanup(func() { _ = m.Terminate() })

	res, err := m.Send(t.Context(), "alice@internal.com", []string{"bob@x.org"}, ctxTestMsg)
	assert.Equal(t, 421, deltasmtp.StatusCode(err))
	require.Len(t, res.Failures, 1)
	assert.Equal(t, int32(1), conns.Load())
}

// If no server address works, the failure is permanent only if every address
// failed permanently: a backup rejecting the client (554) mustn't bounce a mail
// the unreachable primary may take later, in either order.
func TestConnectFailureClassAcrossAddresses(t *testing.T) {
	reject := func(s *tester.FakeSession, _ string) bool {
		s.Reply("554 5.3.2 not accepting mail")
		return true
	}
	rejecting := (&tester.FakeServer{Handlers: map[string]tester.FakeHandler{"EHLO": reject, "HELO": reject}}).Listen(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	closed := l.Addr().String()
	require.NoError(t, l.Close())

	for _, tc := range []struct {
		name      string
		addrs     [][]string
		permanent bool
	}{
		{"unreachable then rejecting", [][]string{{closed}, {rejecting}}, false},
		{"rejecting then unreachable", [][]string{{rejecting}, {closed}}, false},
		{"one group", [][]string{{closed, rejecting}}, false},
		{"all rejecting", [][]string{{rejecting}, {rejecting}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := New(WithServerAddressesPrio(tc.addrs...), WithSecurity(SecurityPlain))
			res, err := m.Send(t.Context(), "alice@internal.com", []string{"bob@x.org"}, ctxTestMsg)
			require.Error(t, err)
			require.Len(t, res.Failures, 1)
			assert.Equal(t, tc.permanent, res.Failures[0].Permanent(), res.Failures[0].Error)
			assert.Equal(t, !tc.permanent, res.Failures[0].Temporary())
		})
	}
}

// hangingServer is a FakeServer that never answers verb, until the test ends.
func hangingServer(t *testing.T, verb string, extensions ...string) string {
	t.Helper()
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	f := &tester.FakeServer{
		Extensions: extensions,
		Handlers: map[string]tester.FakeHandler{
			verb: func(*tester.FakeSession, string) bool { <-release; return false },
		},
	}
	return f.Listen(t)
}

// The Verifier's MAIL (and RSET) are bound to ctx like its RCPT.
func TestVerifierContextDuringMail(t *testing.T) {
	addr := hangingServer(t, "MAIL")
	m := New(WithServerAddresses(addr), WithSecurity(SecurityPlain), WithBasic(client.WithCommandTimeout(time.Minute)))
	v, err := m.Verifier(VerifyRcpt, "alice@internal.com")
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	require.ErrorIs(t, v.Verify(ctx, "bob@x.org"), context.DeadlineExceeded)
	assert.Less(t, time.Since(start), 10*time.Second)
}

// The QUIT of a used up connection (MAILMAX) before reconnecting is bound to ctx.
func TestSendContextDuringQuitBeforeReconnect(t *testing.T) {
	addr := hangingServer(t, "QUIT", "LIMITS MAILMAX=1")
	m := New(WithServerAddresses(addr), WithSecurity(SecurityPlain), WithBasic(client.WithCommandTimeout(time.Minute)))
	t.Cleanup(func() { _ = m.Terminate() })

	_, err := m.Send(t.Context(), "alice@internal.com", []string{"bob@x.org"}, ctxTestMsg)
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err = m.Send(ctx, "alice@internal.com", []string{"bob@x.org"}, ctxTestMsg)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Less(t, time.Since(start), 10*time.Second)
}

// Recipients a Verifier couldn't check (VRFY disabled, Postfix's default) are
// no permanent failures: callers must not drop them as invalid.
func TestVerifyUncheckedNotPermanent(t *testing.T) {
	f := &tester.FakeServer{Handlers: map[string]tester.FakeHandler{
		"VRFY": func(s *tester.FakeSession, _ string) bool {
			s.Reply("502 5.5.1 VRFY command is disabled")
			return true
		},
	}}
	res, err := Verify(t.Context(), VerifyVrfy, "alice@internal.com", []string{"b@y.org", "c@y.org"},
		WithServerAddresses(f.Listen(t)), WithSecurity(SecurityPlain))
	require.NoError(t, err)
	require.Len(t, res.Failures, 1)
	failure := res.Failures[0]
	assert.Equal(t, []string{"b@y.org", "c@y.org"}, failure.Rcpts)
	assert.ErrorIs(t, failure.Error, ErrNotVerified)
	assert.Equal(t, 502, deltasmtp.StatusCode(failure.Error))
	assert.False(t, failure.Permanent())
	assert.True(t, failure.Temporary())
}

// The package functions' final QUIT is bound to ctx as well.
func TestSendContextDuringFinalQuit(t *testing.T) {
	addr := hangingServer(t, "QUIT")
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	res, err := Send(ctx, "alice@internal.com", []string{"bob@x.org"}, ctxTestMsg,
		WithServerAddresses(addr), WithSecurity(SecurityPlain), WithBasic(client.WithCommandTimeout(time.Minute)))
	require.NoError(t, err)
	require.Len(t, res.Responses, 1, "the mail was sent before the QUIT")
	assert.Less(t, time.Since(start), 10*time.Second)
}

// A Verifier whose connection was closed (e.g. by a ctx after its command
// succeeded) reconnects for the next recipient instead of ending.
func TestVerifierReconnectsClosedConnection(t *testing.T) {
	be := testserver.NewBackend()
	addr := startServer(t, be)
	m := New(withTestServer(addr))
	v, err := m.Verifier(VerifyRcpt, "alice@internal.com")
	require.NoError(t, err)

	require.NoError(t, v.Verify(t.Context(), "bob@x.org"))
	require.NoError(t, m.Terminate()) // the connection is gone, the Verifier is still active
	require.NoError(t, v.Verify(t.Context(), "carol@x.org"))
	assert.True(t, v.Active())
	require.NoError(t, v.End())
}
