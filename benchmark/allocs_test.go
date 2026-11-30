package benchmark

import (
	"bytes"
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/uponusolutions/deltasmtp/client"
	"github.com/uponusolutions/deltasmtp/mailer"
)

// maxAllocs are the allocations per sent mail (client and server together, as
// in BenchmarkMailer) which must not increase. Lower them when an optimization
// reduces the allocations, so they can't creep back.
//
// Keyed by message/server/client/connection, as the benchmark names.
var maxAllocs = map[string]float64{
	"Small/NoChunking/NoPipelining/CloseConn": 84,
	"Small/NoChunking/NoPipelining/ReuseConn": 13,
	"Small/NoChunking/Pipelining/CloseConn":   84,
	"Small/NoChunking/Pipelining/ReuseConn":   13,
	"Small/Chunking/NoPipelining/CloseConn":   87,
	"Small/Chunking/NoPipelining/ReuseConn":   13,
	"Small/Chunking/Pipelining/CloseConn":     87,
	"Small/Chunking/Pipelining/ReuseConn":     13,
	"Large/NoChunking/NoPipelining/CloseConn": 84,
	"Large/NoChunking/NoPipelining/ReuseConn": 13,
	"Large/NoChunking/Pipelining/CloseConn":   84,
	"Large/NoChunking/Pipelining/ReuseConn":   13,
	"Large/Chunking/NoPipelining/CloseConn":   87,
	"Large/Chunking/NoPipelining/ReuseConn":   13,
	"Large/Chunking/Pipelining/CloseConn":     87,
	"Large/Chunking/Pipelining/ReuseConn":     13,
}

// TestMailerAllocs fails if sending a mail allocates more than before. It runs
// the BenchmarkMailer configurations with a bytes.Buffer as message source (the
// tester.Buffer of the MinimalReader config makes the allocations depend on
// the read sizes, so they vary between runs).
func TestMailerAllocs(t *testing.T) {
	if raceEnabled {
		// The race detector adds a varying number of allocations, make race
		// runs this test without it.
		t.Skip("allocations are only exact without the race detector")
	}
	if testing.Short() {
		t.Skip("sends a few hundred mails")
	}

	small, err := embedTestdata.ReadFile("testdata/small.eml")
	require.NoError(t, err)
	large, err := embedTestdata.ReadFile("testdata/large.eml")
	require.NoError(t, err)

	const runs = 50

	for _, tc := range []testcase{{eml: small, name: "Small"}, {eml: large, name: "Large"}} {
		for _, sc := range serverConfigs {
			_, s, addr, err := testServer(nil, sc.opts...)
			require.NoError(t, err)
			t.Cleanup(func() { _ = s.Close() })

			for _, cc := range clientConfigs {
				send := func(c *mailer.Mailer) {
					require.NoError(t, sendMailCon(c, bytes.NewBuffer(tc.eml)))
				}

				for _, conn := range []struct {
					name string
					run  func(addr string, opts []client.Option) float64
				}{
					{name: "CloseConn", run: func(addr string, opts []client.Option) float64 {
						return testing.AllocsPerRun(runs, func() {
							c := newMailer(addr, opts)
							require.NoError(t, c.Connect(context.Background()))
							send(c)
							require.NoError(t, c.Disconnect())
						})
					}},
					{name: "ReuseConn", run: func(addr string, opts []client.Option) float64 {
						c := newMailer(addr, opts)
						require.NoError(t, c.Connect(context.Background()))
						defer func() { require.NoError(t, c.Disconnect()) }()
						return testing.AllocsPerRun(runs, func() { send(c) })
					}},
				} {
					name := tc.name + "/" + sc.name + "/" + cc.name + "/" + conn.name
					t.Run(name, func(t *testing.T) {
						limit, ok := maxAllocs[name]
						require.True(t, ok, "no limit for %s", name)

						allocs := conn.run(addr, cc.opts)
						t.Logf("%s: %.0f allocs/op (limit %.0f)", name, allocs, limit)
						require.LessOrEqual(t, allocs, limit,
							"%s allocates more than before, if intended raise the limit in maxAllocs", name)
					})
				}
			}
		}
	}
}
