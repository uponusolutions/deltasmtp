package resolve

import (
	"context"
	"net"
	"testing"

	"github.com/stretchr/testify/require"
)

var (
	errReal     = &net.DNSError{Name: "realerror"}
	errNotFound = &net.DNSError{Name: "notfound", IsNotFound: true}
)

// fakeDNS answers MX and host lookups from maps, a missing name is not found.
type fakeDNS struct {
	mx    map[string][]*net.MX
	mxErr map[string]error
	hosts map[string][]string
	hErr  map[string]error
}

func (f *fakeDNS) LookupMX(_ context.Context, name string) ([]*net.MX, error) {
	if err := f.mxErr[name]; err != nil {
		return nil, err
	}
	if mx, ok := f.mx[name]; ok {
		return mx, nil
	}
	return nil, errNotFound
}

func (f *fakeDNS) LookupHost(_ context.Context, host string) ([]string, error) {
	if err := f.hErr[host]; err != nil {
		return nil, err
	}
	if addrs, ok := f.hosts[host]; ok {
		return addrs, nil
	}
	return nil, errNotFound
}

var testDNS = &fakeDNS{
	mx: map[string][]*net.MX{
		"null.local":  {{Host: ".", Pref: 0}}, // RFC 7505
		"a.local":     {{Host: "smtpa.local", Pref: 1}},
		"b.local":     {{Host: "smtpa.local", Pref: 1}, {Host: "smtpb.local", Pref: 2}},
		"d.local":     {{Host: "smtpa.local", Pref: 1}, {Host: "smtpb.local", Pref: 2}},
		"empty.local": {}, // no MX records without error
		"c.local": {
			{Host: "smtpa.local.", Pref: 1},
			{Host: "smtpb.local", Pref: 1},
			{Host: "smtpc.local", Pref: 2},
			{Host: "smtpd.local", Pref: 2},
			{Host: "smtpe.local", Pref: 3},
		},
	},
	mxErr: map[string]error{"y.local": errReal},
	hosts: map[string][]string{
		"implicit.local": {"192.0.2.1"},
		"empty.local":    {"192.0.2.2"},
		"noaddr.local":   {},
		"localhost":      {"127.0.0.1", "::1"},
		"private.local":  {"10.0.0.5"},
		"mixed.local":    {"192.0.2.3", "fe80::1"},
		"mapped.local":   {"::ffff:127.0.0.1"},
		// LookupHost returns an IP address itself.
		"10.0.0.5":    {"10.0.0.5"},
		"192.0.2.4":   {"192.0.2.4"},
		"[192.0.2.4]": {"192.0.2.4"},
	},
	hErr: map[string]error{"hosterr.local": errReal},
}

func TestLookup(t *testing.T) {
	tests := []struct {
		domain string
		want   [][]string
		err    string
	}{
		{domain: "a.local", want: [][]string{{"smtpa.local:25"}}},
		{domain: "b.local", want: [][]string{{"smtpa.local:25"}, {"smtpb.local:25"}}},
		{domain: "c.local", want: [][]string{
			{"smtpa.local:25", "smtpb.local:25"}, {"smtpc.local:25", "smtpd.local:25"}, {"smtpe.local:25"},
		}},
		// RFC 5321 section 5.1: without MX records the domain is its own mail server.
		{domain: "implicit.local", want: [][]string{{"implicit.local:25"}}},
		{domain: "empty.local", want: [][]string{{"empty.local:25"}}},
		// neither MX records nor an address
		{domain: "z.local"},
		{domain: "noaddr.local"},
		// No implicit MX to internal addresses or address literals, a recipient
		// must not make the sender deliver to itself or an internal network.
		{domain: "localhost"},
		{domain: "private.local"},
		{domain: "mixed.local"},
		{domain: "mapped.local"},
		{domain: "10.0.0.5"},
		{domain: "192.0.2.4"},
		{domain: "[192.0.2.4]"},
		// A null MX means the domain accepts no mail: no fallback, and it must
		// not become ":25" (localhost).
		{domain: "null.local"},
		{domain: "y.local", err: "realerror"},
		{domain: "hosterr.local", err: "realerror"},
	}
	r := New(testDNS)
	for _, tt := range tests {
		t.Run(tt.domain, func(t *testing.T) {
			got, err := r.Lookup(t.Context(), tt.domain)
			if tt.err != "" {
				require.ErrorContains(t, err, tt.err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
}

// Uses the real DNS: a domain which doesn't exist is no error (.invalid is
// reserved by RFC 2606, mx-record.de has a wildcard address record).
func TestLookupNotExisting(t *testing.T) {
	res, err := New(nil).Lookup(t.Context(), "notexisting.invalid")
	require.NoError(t, err)
	require.Nil(t, res)
}

func TestRecipients(t *testing.T) {
	r := New(testDNS)
	res, err := r.Recipients(t.Context(), []string{
		"test@a.local",
		"test@b.local",
		"test@c.local",
		"test2@c.local",
		"test@d.local",
		"test@z.local",
		"test2@z.local",
		"invalid",
		"test@null.local",
	})
	require.NoError(t, err)

	require.Len(t, res.Failures, 3)
	require.ErrorContains(t, res.Failures[0].Error, "no mail server found for z.local")
	require.ErrorIs(t, res.Failures[0].Error, ErrNoMailServer)
	require.True(t, res.Failures[0].Permanent())
	require.Equal(t, []string{"test@z.local", "test2@z.local"}, res.Failures[0].Rcpts)
	require.ErrorContains(t, res.Failures[1].Error, "no domain part in invalid")
	require.ErrorIs(t, res.Failures[1].Error, ErrNoDomain)
	require.True(t, res.Failures[1].Permanent())
	require.Equal(t, []string{"invalid"}, res.Failures[1].Rcpts)
	require.ErrorContains(t, res.Failures[2].Error, "no mail server found for null.local")
	require.ErrorIs(t, res.Failures[2].Error, ErrNoMailServer)
	require.Equal(t, []string{"test@null.local"}, res.Failures[2].Rcpts)

	require.ErrorContains(t, res.Err(), "no domain part in invalid")
	require.ErrorContains(t, res.Err(), "no mail server found for z.local")

	require.Equal(t, []Server{
		{
			Addresses: [][]string{{"smtpa.local:25"}},
			Rcpts:     []string{"test@a.local"},
		},
		{
			Addresses: [][]string{{"smtpa.local:25"}, {"smtpb.local:25"}},
			Rcpts:     []string{"test@b.local", "test@d.local"},
		},
		{
			Addresses: [][]string{
				{"smtpa.local:25", "smtpb.local:25"}, {"smtpc.local:25", "smtpd.local:25"}, {"smtpe.local:25"},
			},
			Rcpts: []string{"test@c.local", "test2@c.local"},
		},
	}, res.Servers)
}

// A failed lookup fails only the recipients of its domain, temporarily, the
// others are resolved.
func TestRecipientsDNSError(t *testing.T) {
	res, err := New(testDNS).Recipients(t.Context(), []string{"test@a.local", "test@y.local", "test2@y.local"})
	require.ErrorContains(t, err, "realerror")
	require.Equal(t, []Server{{Addresses: [][]string{{"smtpa.local:25"}}, Rcpts: []string{"test@a.local"}}}, res.Servers)
	require.Len(t, res.Failures, 1)
	require.Equal(t, []string{"test@y.local", "test2@y.local"}, res.Failures[0].Rcpts)
	require.ErrorIs(t, res.Failures[0].Error, errReal)
	require.True(t, res.Failures[0].Temporary())
}

// Domains are case-insensitive: recipients of one domain in different cases
// share its lookup and its failure.
func TestRecipientsDomainCase(t *testing.T) {
	res, err := New(testDNS).Recipients(t.Context(), []string{"a@A.local", "b@a.LOCAL", "c@Y.local", "d@y.local"})
	require.ErrorIs(t, err, errReal)
	want := Server{Addresses: [][]string{{"smtpa.local:25"}}, Rcpts: []string{"a@A.local", "b@a.LOCAL"}}
	require.Equal(t, []Server{want}, res.Servers)
	require.Len(t, res.Failures, 1)
	require.Equal(t, []string{"c@Y.local", "d@y.local"}, res.Failures[0].Rcpts)
}

// net.Resolver returns the valid MX records together with an error if some are
// malformed, the valid ones are used.
func TestLookupMalformedRecords(t *testing.T) {
	dns := &partialDNS{}
	got, err := New(dns).Lookup(t.Context(), "partial.local")
	require.NoError(t, err)
	require.Equal(t, [][]string{{"smtpa.local:25"}}, got)
}

type partialDNS struct{}

func (partialDNS) LookupMX(context.Context, string) ([]*net.MX, error) {
	return []*net.MX{{Host: "smtpa.local.", Pref: 1}}, &net.DNSError{Err: "cannot unmarshal DNS message"}
}

func (partialDNS) LookupHost(context.Context, string) ([]string, error) { return nil, errNotFound }

type unsortedDNS struct{}

func (unsortedDNS) LookupMX(context.Context, string) ([]*net.MX, error) {
	return []*net.MX{
		{Host: "backup.example.", Pref: 20},
		{Host: "primary.example.", Pref: 10},
		{Host: "backup2.example.", Pref: 20},
	}, nil
}

func (unsortedDNS) LookupHost(context.Context, string) ([]string, error) { return nil, errNotFound }

// A DNS returning the records unsorted doesn't merge the preference groups.
func TestLookupUnsortedRecords(t *testing.T) {
	got, err := New(unsortedDNS{}).Lookup(t.Context(), "x.example")
	require.NoError(t, err)
	require.Equal(t, [][]string{{"primary.example:25"}, {"backup.example:25", "backup2.example:25"}}, got)
}

// The records of the DNS aren't sorted in place, a caching DNS may share them.
func TestLookupKeepsRecords(t *testing.T) {
	records := []*net.MX{
		{Host: "backup.example.", Pref: 20},
		{Host: "primary.example.", Pref: 10},
	}
	dns := &fakeDNS{mx: map[string][]*net.MX{"x.example": records}}
	got, err := New(dns).Lookup(t.Context(), "x.example")
	require.NoError(t, err)
	require.Equal(t, [][]string{{"primary.example:25"}, {"backup.example:25"}}, got)
	require.Equal(t, "backup.example.", records[0].Host, "the slice of the DNS is unchanged")
}

// An internationalized domain is looked up as A-labels, in any form it shares
// the lookup of its A-labels. An invalid one fails permanently, once.
func TestRecipientsIDN(t *testing.T) {
	dns := &fakeDNS{
		mx:    map[string][]*net.MX{"xn--bcher-kva.de": {{Host: "mx.xn--bcher-kva.de", Pref: 1}}},
		hosts: map[string][]string{"xn--mller-kva.de": {"192.0.2.1"}},
	}
	res, err := New(dns).Recipients(t.Context(), []string{
		"bob@bücher.de", "alice@BÜCHER.de", "carol@xn--bcher-kva.de", "dave@müller.de", "eve@ü-.de",
		"frank@Ü-.de",
	})
	require.NoError(t, err)
	require.Equal(t, []Server{
		{
			Addresses: [][]string{{"mx.xn--bcher-kva.de:25"}},
			Rcpts:     []string{"bob@bücher.de", "alice@BÜCHER.de", "carol@xn--bcher-kva.de"},
		},
		{Addresses: [][]string{{"xn--mller-kva.de:25"}}, Rcpts: []string{"dave@müller.de"}}, // implicit MX
	}, res.Servers)
	require.Len(t, res.Failures, 1)
	// The recipients of an invalid domain share one failure, like the ones of
	// a domain without mail server.
	require.Equal(t, []string{"eve@ü-.de", "frank@Ü-.de"}, res.Failures[0].Rcpts)
	require.ErrorIs(t, res.Failures[0].Error, ErrInvalidDomain)
	require.True(t, res.Failures[0].Permanent())

	addrs, err := New(dns).Lookup(t.Context(), "bücher.de")
	require.NoError(t, err)
	require.Equal(t, [][]string{{"mx.xn--bcher-kva.de:25"}}, addrs)
	_, err = New(dns).Lookup(t.Context(), "ü-.de")
	require.ErrorIs(t, err, ErrInvalidDomain)
}

// "user@" has no domain part like "user", it isn't looked up.
func TestRecipientsEmptyDomain(t *testing.T) {
	res, err := New(&fakeDNS{}).Recipients(t.Context(), []string{"user@"})
	require.NoError(t, err)
	require.Len(t, res.Failures, 1)
	require.ErrorIs(t, res.Failures[0].Error, ErrNoDomain)
	require.True(t, res.Failures[0].Permanent())
}
