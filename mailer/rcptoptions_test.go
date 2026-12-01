package mailer

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/deltasmtp/client"
	"github.com/uponusolutions/deltasmtp/server"
	"github.com/uponusolutions/deltasmtp/tester/testserver"
)

// rcptOptionsBackend records the options of every accepted recipient. reject
// rejects a recipient before it is recorded.
func rcptOptionsBackend(reject func(to string) error) (*testserver.Backend, func() map[string]deltasmtp.RcptOptions) {
	var mu sync.Mutex
	got := map[string]deltasmtp.RcptOptions{}
	be := testserver.NewBackend()
	be.Rcpt = func(_ context.Context, to string, opts *deltasmtp.RcptOptions) error {
		if reject != nil {
			if err := reject(to); err != nil {
				return err
			}
		}
		mu.Lock()
		defer mu.Unlock()
		if _, dup := got[to]; dup {
			return fmt.Errorf("%s accepted twice", to)
		}
		o := *opts
		o.Notify = slices.Clone(opts.Notify)
		got[to] = o
		return nil
	}
	return be, func() map[string]deltasmtp.RcptOptions {
		mu.Lock()
		defer mu.Unlock()
		return maps.Clone(got)
	}
}

// distinctRcptOptions returns options for rcpts that differ per recipient.
func distinctRcptOptions(rcpts []string) []*deltasmtp.RcptOptions {
	notify := [][]deltasmtp.DSNNotify{
		{deltasmtp.DSNNotifySuccess},
		{deltasmtp.DSNNotifyFailure, deltasmtp.DSNNotifyDelayed},
		{deltasmtp.DSNNotifyNever},
		{deltasmtp.DSNNotifyFailure},
	}
	opts := make([]*deltasmtp.RcptOptions, len(rcpts))
	for i, rcpt := range rcpts {
		opts[i] = &deltasmtp.RcptOptions{
			Notify:                notify[i%len(notify)],
			OriginalRecipientType: deltasmtp.DSNAddressTypeRFC822,
			OriginalRecipient:     "orig-" + rcpt,
		}
	}
	return opts
}

// requireRcptOptions checks that every recipient arrived with its own options,
// the ones without options (beyond rcptsOptions) with none.
func requireRcptOptions(t *testing.T, got map[string]deltasmtp.RcptOptions, rcpts []string, opts []*deltasmtp.RcptOptions) {
	t.Helper()
	require.Len(t, got, len(rcpts))
	for i, rcpt := range rcpts {
		o, ok := got[rcpt]
		require.True(t, ok, rcpt)
		if i < len(opts) {
			assert.Equal(t, opts[i].Notify, o.Notify, rcpt)
			assert.Equal(t, opts[i].OriginalRecipientType, o.OriginalRecipientType, rcpt)
			assert.Equal(t, opts[i].OriginalRecipient, o.OriginalRecipient, rcpt)
		} else {
			assert.Empty(t, o.Notify, rcpt)
			assert.Empty(t, o.OriginalRecipient, rcpt)
		}
	}
}

// Recipients split into several transactions, by the server's RCPTMAX or
// WithMaxRecipients, keep their own RcptOptions, also with fewer options than
// recipients.
func TestSendAdvancedRcptOptionsSplit(t *testing.T) {
	rcpts := []string{"a@x.org", "b@x.org", "c@x.org", "d@x.org", "e@x.org"}
	for _, pipelining := range []bool{false, true} {
		for name, limit := range map[string]struct{ server, mailer int }{
			"rcptmax": {server: 2, mailer: 1000},
			"mailer":  {server: 0, mailer: 2},
		} {
			for _, nOpts := range []int{len(rcpts), 3, 0} {
				t.Run(fmt.Sprintf("%s/pipelining=%v/options=%d", name, pipelining, nOpts), func(t *testing.T) {
					be, got := rcptOptionsBackend(nil)
					addr := startServer(t, be, server.WithEnableDSN(true), server.WithMaxRecipients(limit.server))
					m := New(withTestServer(addr), WithMaxRecipients(limit.mailer),
						WithBasic(client.WithEnablePIPELINING(pipelining)))
					t.Cleanup(func() { _ = m.Terminate() })

					opts := distinctRcptOptions(rcpts)[:nOpts]
					res, err := m.SendAdvanced(t.Context(), "alice@internal.com", deltasmtp.MailOptions{},
						rcpts, opts, "Subject: x\r\n\r\nbody\r\n")
					require.NoError(t, err)
					assert.Empty(t, res.Failures)
					require.Len(t, res.Responses, 3)
					requireRcptOptions(t, got(), rcpts, opts)
				})
			}
		}
	}
}

// A recipient deferred by "452 4.5.3 too many recipients" goes to the next
// transaction with its own options, ahead of the recipients not sent yet, also if
// it or later recipients have no options (rcptsOptions shorter than rcpts) and
// with rejected recipients shifting the positions.
func TestSendAdvancedRcptOptionsDeferred(t *testing.T) {
	rcpts := []string{"a@x.org", "notfound1@x.org", "b@x.org", "c@x.org", "d@x.org", "notfound2@x.org", "e@x.org"}
	accepted := []string{"a@x.org", "b@x.org", "c@x.org", "d@x.org", "e@x.org"}
	for _, pipelining := range []bool{false, true} {
		for _, nOpts := range []int{len(rcpts), 4, 3} {
			t.Run(fmt.Sprintf("pipelining=%v/options=%d", pipelining, nOpts), func(t *testing.T) {
				// c, the 3rd accepted RCPT, is rejected with 452 4.5.3 the first time.
				var mu sync.Mutex
				deferred := false
				be, got := rcptOptionsBackend(func(to string) error {
					if err := backend.Rcpt(context.Background(), to, nil); err != nil {
						return err // notfound
					}
					mu.Lock()
					defer mu.Unlock()
					if to == "c@x.org" && !deferred {
						deferred = true
						return deltasmtp.NewStatus(452, deltasmtp.EnhancedCode{4, 5, 3}, "Error: too many recipients").Err()
					}
					return nil
				})
				addr := startServer(t, be, server.WithEnableDSN(true), server.WithMaxRecipients(0))
				m := New(withTestServer(addr), WithMaxRecipients(0),
					WithBasic(client.WithEnablePIPELINING(pipelining)))
				t.Cleanup(func() { _ = m.Terminate() })

				all := distinctRcptOptions(rcpts)
				opts := all[:nOpts]
				res, err := m.SendAdvanced(t.Context(), "alice@internal.com", deltasmtp.MailOptions{},
					rcpts, opts, "Subject: x\r\n\r\nbody\r\n")
				require.NoError(t, err)
				require.Len(t, res.Failures, 2)
				assert.Len(t, res.Responses, map[bool]int{false: 3, true: 2}[pipelining])

				// Every accepted recipient got the options at its position in rcpts.
				gotOpts := got()
				require.Len(t, gotOpts, len(accepted))
				for i, rcpt := range rcpts {
					o, ok := gotOpts[rcpt]
					if !ok {
						continue // notfound
					}
					var want []*deltasmtp.RcptOptions
					if i < nOpts {
						want = all[i : i+1]
					}
					requireRcptOptions(t, map[string]deltasmtp.RcptOptions{rcpt: o}, []string{rcpt}, want)
				}
			})
		}
	}
}
