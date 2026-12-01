package server

import (
	"strconv"
	"strings"

	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/deltasmtp/internal/parse"
)

// handleGreet handles HELO and EHLO, which start a new session in every state.
func (c *Conn) handleGreet(esmtp bool, arg string) error {
	domain, err := parse.HelloArgument(arg)
	if err != nil {
		return deltasmtp.ErrHeloArgRequired
	}

	// Set before Session.Reset below, so it can read them with Conn.ESMTP and
	// Conn.Hostname. Restored if it fails: the greeting is rejected, the client
	// keeps what it negotiated before (e.g. the AUTH mechanisms of its EHLO).
	prevESMTP, prevHelo := c.client.esmtp, c.client.helo
	c.client.esmtp = esmtp
	c.client.helo = domain

	// RFC 5321: "An EHLO command MAY be issued by a client later in the session"
	// RFC 5321: "... the SMTP server MUST clear all buffers
	// and reset the state exactly as if a RSET command has been issued."
	if c.state != stateInit && c.state != stateEnforceSecureConnection && c.state != stateEnforceAuthentication {
		err := c.reset()
		if err != nil {
			c.client.esmtp, c.client.helo = prevESMTP, prevHelo
			return err
		}
	}

	if c.server.enforceSecureConnection && !c.isTLS() {
		c.state = stateEnforceSecureConnection
	} else if c.server.enforceAuthentication && !c.client.didAuth {
		c.state = stateEnforceAuthentication
	} else {
		c.state = stateGreeted
	}

	c.client.mechanisms = nil
	if !esmtp {
		return c.reply(deltasmtp.NewStatus(250, deltasmtp.EnhancedCode{}, c.server.hostname+" greets "+c.client.helo))
	}

	if s, ok := c.session.(AuthSession); ok {
		c.client.mechanisms = s.AuthMechanisms(c.ctx)
	}

	// Without any auth mechanism no authentication can happen: a deadlock. Not
	// checked while STARTTLS is possible (a session may offer mechanisms over
	// TLS only) and after AUTH.
	if len(c.client.mechanisms) == 0 && c.state == stateEnforceAuthentication &&
		(c.isTLS() || c.server.tlsConfig == nil) {
		return deltasmtp.ErrNoAuthMechanism
	}

	return c.reply(c.handleGreetResponse())
}

func (c *Conn) handleGreetResponse() *deltasmtp.Status {
	ext := c.server.extensions
	lines := make([]string, 0, 3+len(ext.beforeTLS)+len(ext.afterAuth))

	lines = append(lines, c.server.hostname+" greets "+c.client.helo)
	lines = append(lines, ext.beforeTLS...)
	if !c.isTLS() && c.server.tlsConfig != nil {
		lines = append(lines, "STARTTLS")
	}
	if len(c.client.mechanisms) > 0 {
		lines = append(lines, "AUTH "+strings.Join(c.client.mechanisms, " "))
	}
	lines = append(lines, ext.afterAuth...)

	return deltasmtp.NewStatusLines(250, deltasmtp.EnhancedCode{}, lines)
}

// extensions are the EHLO reply lines which only depend on the server options,
// they are built once by New. STARTTLS and AUTH depend on the connection and
// are put in between.
type extensions struct {
	beforeTLS []string
	afterAuth []string
}

func newExtensions(s *Server) extensions {
	before := []string{"PIPELINING", "8BITMIME", "ENHANCEDSTATUSCODES"}
	if s.enableCHUNKING {
		before = append(before, "CHUNKING")
	}

	var after []string
	if s.enableSMTPUTF8 {
		after = append(after, "SMTPUTF8")
	}
	// REQUIRETLS is advertised on unencrypted connections as well, e.g. in a
	// trusted network only the delivery leaving it has to be encrypted.
	if s.enableREQUIRETLS {
		after = append(after, "REQUIRETLS")
	}
	if s.enableBINARYMIME {
		after = append(after, "BINARYMIME")
	}
	if s.enableDSN {
		after = append(after, "DSN")
	}
	if s.enableXOORG {
		after = append(after, "XOORG")
	}
	if s.maxMessageBytes > 0 {
		after = append(after, "SIZE "+strconv.FormatInt(s.maxMessageBytes, 10))
	} else {
		after = append(after, "SIZE")
	}
	if limits := limits(s); limits != "" {
		after = append(after, "LIMITS"+limits)
	}
	if s.enableRRVS {
		after = append(after, "RRVS")
	}
	if s.enableDELIVERBY {
		// maximum of nine digits
		if s.minimumDeliverInSeconds > 0 && s.minimumDeliverInSeconds <= 999999999 {
			after = append(after, "DELIVERBY "+strconv.Itoa(s.minimumDeliverInSeconds))
		} else {
			after = append(after, "DELIVERBY")
		}
	}
	if s.enableMTPRIORITY {
		if s.mtPriorityProfile != deltasmtp.PriorityUnspecified {
			after = append(after, "MT-PRIORITY "+string(s.mtPriorityProfile))
		} else {
			after = append(after, "MT-PRIORITY")
		}
	}

	return extensions{beforeTLS: before, afterAuth: after}
}

// limits returns the RFC 9422 LIMITS parameters with a leading space, or ""
// if there are none. Values are only valid from 1 to 999999, a larger limit
// isn't advertised (but still enforced).
func limits(s *Server) string {
	var sb strings.Builder
	for _, l := range []struct {
		prefix string
		value  int
	}{
		{" MAILMAX=", s.maxTransactions},
		{" RCPTMAX=", s.maxRecipients},
	} {
		if l.value > 0 && l.value <= 999999 {
			sb.WriteString(l.prefix)
			sb.WriteString(strconv.Itoa(l.value))
		}
	}
	return sb.String()
}
