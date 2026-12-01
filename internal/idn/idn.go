// Package idn converts internationalized domain names (e.g. "bücher.de") to
// their ASCII form ("xn--bcher-kva.de", A-labels, RFC 5890) for DNS and for
// SMTP without SMTPUTF8 (RFC 5321 only allows ASCII domains).
//
// An ASCII name is returned unchanged without allocating, only a name with a
// non-ASCII byte is converted with the IDNA lookup profile (UTS #46: mapped to
// lower case, normalized and validated).
package idn

import (
	"errors"
	"net"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/idna"
)

// ErrInvalid is the error of a domain that isn't a valid internationalized
// domain name, e.g. with a character not allowed in domains.
var ErrInvalid = errors.New("invalid internationalized domain name")

// ToASCII returns domain with its labels as A-labels, unchanged if it is ASCII.
func ToASCII(domain string) (string, error) {
	if IsASCII(domain) {
		return domain, nil
	}
	ascii, err := idna.Lookup.ToASCII(domain)
	if err != nil {
		return "", errors.Join(ErrInvalid, err)
	}
	return ascii, nil
}

// Mailbox returns mailbox (local-part@domain) with its domain as A-labels. The
// local part is kept: it has no ASCII form, only SMTPUTF8 allows non-ASCII there.
// A mailbox without '@' or with an ASCII domain is returned unchanged.
func Mailbox(mailbox string) (string, error) {
	local, domain, found := strings.CutLast(mailbox, "@")
	if !found || IsASCII(domain) {
		return mailbox, nil
	}
	ascii, err := ToASCII(domain)
	if err != nil {
		return "", err
	}
	return local + "@" + ascii, nil
}

// HostPort returns hostport (host:port) with its host as A-labels, unchanged if
// it is ASCII or not a host:port.
func HostPort(hostport string) (string, error) {
	if IsASCII(hostport) {
		return hostport, nil
	}
	host, port, err := net.SplitHostPort(hostport)
	if err != nil {
		return hostport, nil //nolint:nilerr // left to the dialer, it reports the malformed address
	}
	if host, err = ToASCII(host); err != nil {
		return "", err
	}
	return net.JoinHostPort(host, port), nil
}

// IsASCII reports whether s has only ASCII bytes.
func IsASCII(s string) bool {
	for i := range len(s) {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}
