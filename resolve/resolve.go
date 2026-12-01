// Package resolve finds the mail servers of recipients by their MX records,
// falling back to the domain itself if it has none (RFC 5321 section 5.1).
package resolve

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"

	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/deltasmtp/internal/idn"
)

// DNS is the part of *net.Resolver the Resolver needs.
type DNS interface {
	LookupMX(ctx context.Context, name string) ([]*net.MX, error)
	// LookupHost is used for domains without MX records (implicit MX).
	LookupHost(ctx context.Context, host string) ([]string, error)
}

// Resolver resolves the mail servers of recipients.
type Resolver struct {
	dns DNS
}

// New creates a new resolver. If nil is given the net.DefaultResolver is used.
func New(dns DNS) Resolver {
	return Resolver{
		dns: cmp.Or[DNS](dns, net.DefaultResolver),
	}
}

// Server contains prioritized server addresses for specific recipients.
type Server struct {
	Addresses [][]string
	Rcpts     []string
}

var (
	// ErrNoMailServer is the error of a recipient whose domain has no mail server:
	// it doesn't exist, has neither MX records nor a public address, or a null MX.
	ErrNoMailServer error = permanentError("no mail server found")
	// ErrNoDomain is the error of a recipient without domain part, e.g. "user"
	// or "user@".
	ErrNoDomain error = permanentError("no domain part")
	// ErrInvalidDomain is the error of a recipient whose domain is an invalid
	// internationalized domain name, e.g. with a character not allowed in
	// domains: it has no ASCII form (A-labels, RFC 5890) to look up.
	ErrInvalidDomain error = permanentError("invalid domain")
)

// permanentError is a resolve error retrying can't fix, see deltasmtp.Failure.Permanent.
type permanentError string

func (e permanentError) Error() string { return string(e) }

// Permanent marks the error as permanent.
func (permanentError) Permanent() bool { return true }

// Result contains the servers of the resolved recipients and the failures of
// the others: permanent ones match ErrNoMailServer, ErrNoDomain or
// ErrInvalidDomain, temporary ones are the errors of failed DNS lookups.
type Result struct {
	Servers  []Server
	Failures deltasmtp.Failures
}

// Err returns the failures joined as one error, nil if there are none.
func (r *Result) Err() error {
	return r.Failures.Err()
}

func (r *Result) addError(rcpt string, err error) int {
	r.Failures = append(r.Failures, deltasmtp.Failure{
		Rcpts: []string{rcpt},
		Error: err,
	})
	return len(r.Failures) - 1
}

func (r *Result) addServer(rcpt string, addresses [][]string) int {
	for i, server := range r.Servers {
		if slices.EqualFunc(addresses, server.Addresses, slices.Equal) {
			r.Servers[i].Rcpts = append(r.Servers[i].Rcpts, rcpt)
			return i
		}
	}

	r.Servers = append(r.Servers, Server{Rcpts: []string{rcpt}, Addresses: addresses})

	return len(r.Servers) - 1
}

type cache struct {
	index int
	err   error
}

// Recipients resolves the smtp servers for specific recipients and groups them.
// Recipients that can't be resolved are failures in the result, grouped by
// domain: permanent ones (ErrNoMailServer, ErrNoDomain, ErrInvalidDomain) and
// temporary ones for a failed DNS lookup, e.g. the network is offline or the DNS
// server doesn't respond. The error joins the failed lookups, the other
// recipients are resolved nevertheless.
func (r Resolver) Recipients(ctx context.Context, rcpts []string) (Result, error) {
	res := Result{}
	domainToServer := map[string]cache{}
	var lookupErrs []error

	for _, rcpt := range rcpts {
		_, domain, found := strings.CutLast(rcpt, "@")
		if !found || domain == "" { // e.g. "user@"
			res.addError(rcpt, fmt.Errorf("%w in %s", ErrNoDomain, rcpt))
			continue
		}
		// Domains are case-insensitive (RFC 5321 section 2.4), one lookup per
		// domain. ToLower doesn't allocate for a lower case domain, nor
		// ToASCII for an ASCII one. An internationalized domain is looked up
		// as A-labels ("bücher.de" is "xn--bcher-kva.de"). An invalid domain
		// is cached as it is, its recipients share a failure: it isn't ASCII,
		// it can't collide with A-labels.
		domain = strings.ToLower(domain)
		ascii, invalid := idn.ToASCII(domain)
		if invalid == nil {
			domain = ascii
		}

		c, ok := domainToServer[domain]
		if ok {
			if c.err != nil {
				res.Failures[c.index].Rcpts = append(res.Failures[c.index].Rcpts, rcpt)
			} else {
				res.Servers[c.index].Rcpts = append(res.Servers[c.index].Rcpts, rcpt)
			}
			continue
		}
		if invalid != nil {
			err := fmt.Errorf("%w %s: %w", ErrInvalidDomain, domain, invalid)
			domainToServer[domain] = cache{index: res.addError(rcpt, err), err: err}
			continue
		}

		addresses, err := r.Lookup(ctx, domain)
		if err != nil {
			// Only this domain fails, temporarily: the error isn't permanent.
			lookupErrs = append(lookupErrs, err)
			domainToServer[domain] = cache{index: res.addError(rcpt, err), err: err}
			continue
		}

		if len(addresses) == 0 {
			err = fmt.Errorf("%w for %s", ErrNoMailServer, domain)
			domainToServer[domain] = cache{
				index: res.addError(rcpt, err),
				err:   err,
			}
			continue
		}
		domainToServer[domain] = cache{
			index: res.addServer(rcpt, addresses),
		}
	}

	return res, errors.Join(lookupErrs...)
}

// Lookup returns the addresses (host:25) of the mail servers of domain, grouped
// by preference, most preferred first.
//
// Without MX records the domain itself is the mail server if it has an address
// (implicit MX, RFC 5321 section 5.1). It returns nil, nil if the domain doesn't
// exist, has neither MX records nor an address, or has a null MX (RFC 7505, the
// domain accepts no mail). An error means the DNS request failed, or matches
// ErrInvalidDomain for an internationalized domain without ASCII form; one is
// looked up as A-labels, e.g. "bücher.de" as "xn--bcher-kva.de".
//
// The implicit MX is refused for an address literal (e.g. "10.0.0.1" or
// "[10.0.0.1]") and for a domain with a loopback, private, link-local or
// unspecified address (e.g. "localhost"). This is no protection against
// internal hosts: MX records aren't checked, and the address is resolved again
// when connecting. To keep a sender off internal networks, refuse the addresses
// when connecting with client.WithDialControl (see mailer.WithBasic).
func (r Resolver) Lookup(ctx context.Context, domain string) ([][]string, error) {
	ascii, err := idn.ToASCII(domain)
	if err != nil {
		return nil, fmt.Errorf("%w %s: %w", ErrInvalidDomain, domain, err)
	}
	domain = ascii
	mxs, err := r.dns.LookupMX(ctx, domain)
	// With malformed records net.Resolver returns the valid ones and an error.
	if err != nil && !isNotFound(err) && len(mxs) == 0 {
		return nil, err
	}
	if len(mxs) == 0 {
		return r.implicitMX(ctx, domain)
	}
	// net.Resolver sorts by preference (randomized within one), a DNS of WithDNS
	// may not: the stable sort keeps the order within a preference. Sorted in a
	// copy, a DNS may share the slice it returned (e.g. a cache), concurrently.
	mxs = slices.Clone(mxs)
	slices.SortStableFunc(mxs, func(a, b *net.MX) int { return cmp.Compare(a.Pref, b.Pref) })

	res := [][]string{}

	var prio uint16
	for _, mx := range mxs {
		name := strings.TrimSuffix(mx.Host, ".")
		if name == "" {
			// A null MX: without the check the empty host would dial localhost.
			continue
		}
		host := net.JoinHostPort(name, "25")
		if len(res) == 0 || mx.Pref > prio {
			prio = mx.Pref
			res = append(res, []string{host})
			continue
		}
		res[len(res)-1] = append(res[len(res)-1], host)
	}

	if len(res) == 0 {
		return nil, nil
	}
	return res, nil
}

// implicitMX returns the domain as its own mail server if it has an address,
// only public addresses are accepted.
func (r Resolver) implicitMX(ctx context.Context, domain string) ([][]string, error) {
	if strings.HasPrefix(domain, "[") || net.ParseIP(domain) != nil {
		return nil, nil
	}
	addrs, err := r.dns.LookupHost(ctx, domain)
	if err != nil {
		if isNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	if len(addrs) == 0 || slices.ContainsFunc(addrs, isInternal) {
		return nil, nil
	}
	return [][]string{{net.JoinHostPort(domain, "25")}}, nil
}

// isInternal reports whether addr isn't a public unicast address, e.g. a
// loopback or private address.
func isInternal(addr string) bool {
	ip, err := netip.ParseAddr(addr)
	if err != nil {
		return true
	}
	ip = ip.Unmap()
	return !ip.IsGlobalUnicast() || ip.IsPrivate()
}

// isNotFound reports whether err means the domain or the record doesn't exist.
func isNotFound(err error) bool {
	dnsErr, ok := errors.AsType[*net.DNSError](err)
	return ok && dnsErr.IsNotFound
}
