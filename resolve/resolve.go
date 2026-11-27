// Package resolve implements a resolver to get prioritized server addresses for recipients.
// Typically by retrieving mx records by dns.
package resolve

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
)

// LookupMX describes the functions needed for a struct to be used as a resolver.
type LookupMX interface {
	LookupMX(ctx context.Context, name string) ([]*net.MX, error)
}

// Resolver is
type Resolver struct {
	resolver LookupMX
}

// New creates a new resolver. If nil is given the net.DefaultResolver is used.
func New(resolver LookupMX) Resolver {
	return Resolver{
		resolver: cmp.Or[LookupMX](resolver, net.DefaultResolver),
	}
}

// Server contains prioritized server addresses for specific recipients.
type Server struct {
	Addresses [][]string
	Rcpts     []string
}

// Failure contains recipients where no server could be resolved and the corresponding error.
type Failure struct {
	Error error
	Rcpts []string
}

// Result contains the servers of the resolved recipients and the failures of the others.
type Result struct {
	Servers  []Server
	Failures []Failure
}

// Err returns the failures joined as one error, nil if there are none.
func (r *Result) Err() error {
	fails := make([]error, len(r.Failures))
	for i, fail := range r.Failures {
		fails[i] = fmt.Errorf("error for %s: %w", fail.Rcpts, fail.Error)
	}
	return errors.Join(fails...)
}

func (r *Result) addError(rcpt string, err error) int {
	r.Failures = append(r.Failures, Failure{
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
// If an error returns, then there was an error resolving the MX-Record for the domains of the recipients.
// For example if the network is offline or the dns server isn't responding.
// Failures inside the result are permanent errors like no mx record could be found or
// the domain could not be extracted.
func (r *Resolver) Recipients(ctx context.Context, rcpts []string) (Result, error) {
	res := Result{}
	domainToServer := map[string]cache{}

	for _, rcpt := range rcpts {
		_, domain, found := strings.CutLast(rcpt, "@")
		if !found {
			res.addError(rcpt, fmt.Errorf("couldn't extract domain part of %s", rcpt))
			continue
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

		addresses, err := r.Lookup(ctx, domain)
		if err != nil {
			return res, err
		}

		if len(addresses) == 0 {
			err = fmt.Errorf("domain resolve failed, no mx record found for %s", domain)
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

	return res, nil
}

// Lookup returns prioritized server addresses for a specific domains.
// It returns nil,nil if no mx record is found and an error if the dns request didn't worked.
func (r *Resolver) Lookup(ctx context.Context, domain string) ([][]string, error) {
	// LookupMX returns the DNS MX records for the given domain name sorted by preference.
	// => We can assume it is sorted and just need
	mxs, err := r.resolver.LookupMX(ctx, domain)
	if err != nil {
		netErr := &net.DNSError{}
		if errors.As(err, &netErr) && netErr.IsNotFound {
			return nil, nil
		}
		return nil, err
	}

	res := [][]string{}

	var prio uint16
	for i := range mxs {
		host := net.JoinHostPort(strings.TrimSuffix(mxs[i].Host, "."), "25")
		if mxs[i].Pref > prio || i == 0 {
			prio = mxs[i].Pref
			res = append(res, []string{host})
			continue
		}
		res[len(res)-1] = append(res[len(res)-1], host)
	}

	return res, nil
}
