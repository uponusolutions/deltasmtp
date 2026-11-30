// Package sender undoes the rewriting of envelope senders: ParseBATV returns
// the original sender of a BATV (bounce address tag validation) address,
// ParseSRS the forwarding address of an SRS (sender rewriting scheme) address
// in the form of Exchange Online, not the original sender encoded in it.
package sender

import (
	"regexp"
)

/*
   https://github.com/moisseev/rspamd/blob/master/rules/misc.lua

    Detect PRVS/BATV addresses to avoid FORGED_SENDER
    https://en.wikipedia.org/wiki/Bounce_Address_Tag_Validation

    Signature syntax:
        prvs=TAG=USER@example.com       BATV draft (https://tools.ietf.org/html/draft-levine-smtp-batv-01)
        btv1==TAG==USER@example.com     Barracuda appliance
        msprvs1=TAG=USER@example.com    Sparkpost email delivery service

    The order prvs=USER=TAG@example.com of some MTAs isn't supported, it can't
    be told apart from the draft's: ParseBATV takes the last part as USER.
*/

const (
	// The prefixes are case-insensitive, some MTAs send PRVS=.
	regexpBATV = "^(?i:(?:prvs|msprvs1)=[^=]+=|btv1==[^=]+==)([^@]+@(?:[^@]+))$"
	regexpSRS  = "^([^+]+)\\+SRS=[^=]+=[^=]+=[^=]+=[^@]+@([^@]+)$"
)

var (
	compiledRegexpBATV = regexp.MustCompile(regexpBATV)
	compiledRegexpSRS  = regexp.MustCompile(regexpSRS)
)

// ParseBATV parses src to extract a BATV address.
// When BATV extraction is not possible or needed, src is returned.
func ParseBATV(src string) string {
	res := compiledRegexpBATV.FindStringSubmatch(src)
	if len(res) == 2 {
		return res[1]
	}
	return src
}

// ParseSRS parses src to extract the forwarding sender from SRS (Exchange Online).
// When SRS extraction is not possible or needed, src is returned.
func ParseSRS(src string) string {
	res := compiledRegexpSRS.FindStringSubmatch(src)
	if len(res) == 3 {
		return res[1] + "@" + res[2]
	}
	return src
}

// Parse combines ParseSRS and ParseBATV.
func Parse(src string) string {
	return ParseBATV(ParseSRS(src))
}
