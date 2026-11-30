package mailer

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/deltasmtp/client"
	"github.com/uponusolutions/deltasmtp/tester/testserver"
)

// refusedRcpts contains an address the client refuses between valid ones and a rejected one
// after it, with pipelining the responses must still be matched to the right recipients.
var refusedRcpts = []string{"bob@external.com", "bad\r\n@external.com", "notfound@external.com", "carol@external.com"}

// requireRefusedFailures checks the failures of refusedRcpts.
func requireRefusedFailures(t *testing.T, failures deltasmtp.Failures) {
	t.Helper()

	require.Len(t, failures, 2)
	assert.Equal(t, []string{"bad\r\n@external.com"}, failures[0].Rcpts)
	require.ErrorIs(t, failures[0].Error, client.ErrRefused)
	assert.Equal(t, []string{"notfound@external.com"}, failures[1].Rcpts)
	require.ErrorContains(t, failures[1].Error, "550")
}

// TestMailer_RefusedRcpt checks that a recipient refused by the client is a failure
// and keeps the connection.
func TestMailer_RefusedRcpt(t *testing.T) {
	for _, pc := range pipeliningCases {
		t.Run(pc.name, func(t *testing.T) {
			srv, opts := newVerifyServer(t, pc.pipelining)
			m := New(opts...)
			t.Cleanup(func() { _ = m.Terminate() })

			res, err := m.Send(t.Context(), "alice@internal.com", refusedRcpts,
				"Hello World!\r\n")
			status, failures := unpack(res)
			require.NoError(t, err)
			require.NotNil(t, status)
			requireRefusedFailures(t, failures)

			// every recipient refused
			res, err = m.Send(t.Context(), "alice@internal.com", refusedRcpts[1:2],
				"Hello World!\r\n")
			status, failures = unpack(res)
			require.NoError(t, err)
			assert.Nil(t, status)
			require.Len(t, failures, 1)

			assert.True(t, m.Connected())
			assert.Equal(t, 1, connections(srv))
		})
	}
}

// TestMailer_RefusedMail checks that a MAIL FROM refused by the client is returned
// as error and keeps the connection.
func TestMailer_RefusedMail(t *testing.T) {
	for _, pc := range pipeliningCases {
		t.Run(pc.name, func(t *testing.T) {
			srv, opts := newVerifyServer(t, pc.pipelining)
			m := New(opts...)
			t.Cleanup(func() { _ = m.Terminate() })

			_, err := m.SendAdvanced(t.Context(), "alice@internal.com", deltasmtp.MailOptions{RequireTLS: true},
				[]string{"bob@external.com"}, nil, "Hello World!\r\n")
			require.ErrorIs(t, err, client.ErrRefused)

			res, err := m.Send(t.Context(), "alice@internal.com", []string{"bob@external.com"},
				"Hello World!\r\n")
			_, failures := unpack(res)
			require.NoError(t, err)
			require.Empty(t, failures)
			assert.Equal(t, 1, connections(srv))
		})
	}
}

func TestClient_SendMailDirectFail(t *testing.T) {
	data := []byte("Hello World!")
	from := "alice@internal.com"
	recipients := []string{"Bob@external.com", "notfound@external.com"}

	rec, err := Send(
		context.Background(),
		from,
		recipients,
		data,
		withTestServer(addr[0]),
		WithBasic(client.WithEnablePIPELINING(false)),
	)
	require.Len(t, rec.Failures, 1)
	require.Equal(t, []string{"notfound@external.com"}, rec.Failures[0].Rcpts)
	require.ErrorContains(t, rec.Failures[0].Error, "550")

	require.NoError(t, err)

	// Lookup email.
	m, found := testserver.GetBackend(s[0]).Load(from, []string{"Bob@external.com"})
	assert.True(t, found)

	t.Logf("Found %t, mail %+v\n", found, m)
}

func TestClient_SendMailDirectFailPipelining(t *testing.T) {
	data := []byte("Hello World!")
	from := "alice@internal.com"
	recipients := []string{"Bob@external.com", "notfound@external.com", "mal@external.com"}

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
	m, found := testserver.GetBackend(s[0]).Load(from, []string{"Bob@external.com", "mal@external.com"})
	assert.True(t, found)

	t.Logf("Found %t, mail %+v\n", found, m)
}

func TestClient_SendMailDirectAllRejectedPipelining(t *testing.T) {
	data := []byte("Hello World!")
	from := "alice@internal.com"
	recipients := []string{"notfound@external.com"}

	res, err := Send(
		context.Background(),
		from,
		recipients,
		data,
		withTestServer(addr[0]),
		WithBasic(client.WithEnablePIPELINING(true)),
	)
	require.NoError(t, err)

	require.Empty(t, res.Responses)
	require.Len(t, res.Failures, 1)
	require.Equal(t, recipients, res.Failures[0].Rcpts)
}

var pipeliningCases = []struct {
	name       string
	pipelining bool
}{
	{name: "without pipelining"},
	{name: "with pipelining", pipelining: true},
}

// sendReport sends a mail to rcpts and returns the report, failing the test on
// a transport level error.
func sendReport(t *testing.T, rcpts []string, pipelining bool) Report {
	t.Helper()

	opts := []Option{withTestServer(addr[0]), WithBasic(client.WithEnablePIPELINING(pipelining))}

	res, err := Send(
		context.Background(),
		"alice@internal.com",
		rcpts,
		"Hello World!",
		opts...,
	)
	require.NoError(t, err)

	return res
}

// TestClient_SendMailAllRejectedKeepsPerRcptFailures checks that the individual
// rejection reasons survive when every recipient is refused.
//
// A server following RFC 2920 3.2 (3) answers DATA negatively once no valid
// recipient is left, so the transaction ends in an error. That error describes
// the transaction ("no valid recipients"), not any single address, and must not
// replace the per recipient 550s that were already collected.
func TestClient_SendMailAllRejectedKeepsPerRcptFailures(t *testing.T) {
	rcpts := []string{"notfound1@external.com", "notfound2@external.com", "notfound3@external.com"}

	for _, tc := range pipeliningCases {
		t.Run(tc.name, func(t *testing.T) {
			res := sendReport(t, rcpts, tc.pipelining)

			assert.Empty(t, res.Responses, "nothing was delivered")
			require.Len(t, res.Failures, len(rcpts), "one failure per recipient")

			byRcpt := map[string]error{}
			for _, f := range res.Failures {
				require.Len(t, f.Rcpts, 1,
					"a failure must name a single recipient, got %v", f.Rcpts)
				byRcpt[f.Rcpts[0]] = f.Error
			}

			for _, rcpt := range rcpts {
				err, ok := byRcpt[rcpt]
				require.True(t, ok, "no failure reported for %s", rcpt)

				var status *deltasmtp.StatusError
				require.ErrorAs(t, err, &status)
				assert.Equal(t, 550, status.Code,
					"%s must carry its own rejection, not the DATA rejection", rcpt)
				assert.Contains(t, err.Error(), rcpt,
					"%s must carry its own reply text", rcpt)
			}
		})
	}
}

// TestClient_SendMailPartiallyRejectedKeepsPerRcptFailures is the counterpart:
// the accepted recipients still get a response and are not blamed for the
// rejection of another address.
func TestClient_SendMailPartiallyRejectedKeepsPerRcptFailures(t *testing.T) {
	accepted := []string{"Bob@external.com", "mal@external.com"}
	rejected := "notfound1@external.com"
	rcpts := []string{accepted[0], rejected, accepted[1]}

	for _, tc := range pipeliningCases {
		t.Run(tc.name, func(t *testing.T) {
			res := sendReport(t, rcpts, tc.pipelining)

			require.Len(t, res.Failures, 1)
			assert.Equal(t, []string{rejected}, res.Failures[0].Rcpts)

			require.Len(t, res.Responses, 1)
			assert.Equal(t, accepted, res.Responses[0].Rcpts,
				"delivered recipients must exclude the rejected one")
			// The accepted recipients share rcpts until the rejected one.
			assert.Equal(t, []string{accepted[0], rejected, accepted[1]}, rcpts,
				"the recipients of the caller must not be modified")
		})
	}
}

// TestClient_SendMailPartiallyRejectedManyRcpts checks that a partial rejection
// doesn't make Send slow with many recipients. Sorting out the accepted
// recipients must not compare every recipient with every failure.
//
// The time is compared with the same send without rejections, so the network
// part, the race detector and the machine speed cancel out.
func TestClient_SendMailPartiallyRejectedManyRcpts(t *testing.T) {
	const n = 50000

	send := func(rcpts []string) (Report, time.Duration) {
		start := time.Now()
		res, err := Send(
			context.Background(),
			"alice@internal.com",
			rcpts,
			"Hello World!",
			withTestServer(addr[2]),
			WithBasic(client.WithEnablePIPELINING(true)),
			WithMaxRecipients(0),
		)
		require.NoError(t, err)
		return res, time.Since(start)
	}

	// every second recipient is rejected
	rcpts := make([]string, n)
	accepted := make([]string, 0, n/2)
	for i := range rcpts {
		if i%2 == 1 {
			rcpts[i] = fmt.Sprintf("notfound%d@external.com", i)
		} else {
			rcpts[i] = fmt.Sprintf("%d@external.com", i)
			accepted = append(accepted, rcpts[i])
		}
	}

	_, baseline := send(makeEmails(n))
	res, partial := send(rcpts)

	require.Len(t, res.Failures, n/2)
	require.Len(t, res.Responses, 1)
	require.Equal(t, accepted, res.Responses[0].Rcpts)

	limit := max(5*baseline, 500*time.Millisecond)
	require.Less(t, partial, limit,
		"partial rejection took %v, the send without rejections %v", partial, baseline)
}

func TestAcceptedRcpts(t *testing.T) {
	errRejected := errors.New("rejected")
	fail := func(rcpts ...string) deltasmtp.Failure { return deltasmtp.Failure{Rcpts: rcpts, Error: errRejected} }

	for name, tc := range map[string]struct {
		rcpts    []string
		failures deltasmtp.Failures
		want     []string
	}{
		"keeps order": {
			rcpts:    []string{"a", "b", "c", "d"},
			failures: deltasmtp.Failures{fail("b"), fail("d")},
			want:     []string{"a", "c"},
		},
		"failure out of order": {
			rcpts:    []string{"a", "b", "c"},
			failures: deltasmtp.Failures{fail("c"), fail("a")},
			want:     []string{"b"},
		},
		"failure with multiple recipients": {
			rcpts:    []string{"a", "b", "c"},
			failures: deltasmtp.Failures{fail("a", "c")},
			want:     []string{"b"},
		},
		"duplicate recipient is removed each time": {
			rcpts:    []string{"a", "b", "a"},
			failures: deltasmtp.Failures{fail("a")},
			want:     []string{"b"},
		},
		"unknown failed recipient": {
			rcpts:    []string{"a", "b"},
			failures: deltasmtp.Failures{fail("x"), fail("y"), fail("z")},
			want:     []string{"a", "b"},
		},
		"all rejected": {
			rcpts:    []string{"a", "b"},
			failures: deltasmtp.Failures{fail("a"), fail("b")},
			want:     []string{},
		},
	} {
		t.Run(name, func(t *testing.T) {
			rcpts := slices.Clone(tc.rcpts)
			require.Equal(t, tc.want, acceptedRcpts(rcpts, tc.failures))
			require.Equal(t, tc.rcpts, rcpts, "rcpts must not be modified")
		})
	}
}

func TestClient_AllRejectedKeepsConnection(t *testing.T) {
	c := New(withTestServer(addr[0]), WithBasic(client.WithEnablePIPELINING(true)))

	require.NoError(t, c.Connect(t.Context()))
	t.Cleanup(func() { _ = c.Terminate() })

	res, err := c.Send(t.Context(), "alice@internal.com",
		[]string{"notfound1@external.com"}, "Hello World!")
	_, failures := unpack(res)

	// the rejection of DATA/BDAT without a recipient must not hide the recipient failures
	require.NoError(t, err)
	require.Len(t, failures, 1)
	assert.True(t, c.Connected(), "connection must survive an all rejected transaction")
}

func TestClient_AllRejectedChunkingKeepsConnection(t *testing.T) {
	c := New(withTestServer(addr[2]), WithBasic(client.WithEnablePIPELINING(true)))

	require.NoError(t, c.Connect(t.Context()))
	t.Cleanup(func() { _ = c.Terminate() })

	res, err := c.Send(t.Context(), "alice@internal.com",
		[]string{"notfound1@external.com"}, "Hello World!")
	_, failures := unpack(res)

	// the rejection of DATA/BDAT without a recipient must not hide the recipient failures
	require.NoError(t, err)
	require.Len(t, failures, 1)
	assert.True(t, c.Connected(), "connection must survive an all rejected transaction")
}
