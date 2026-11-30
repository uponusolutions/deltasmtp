package server

import (
	"encoding/base64"
	"slices"
	"strings"

	"github.com/uponusolutions/deltasmtp"
)

// handleAuth runs the SASL exchange of AUTH (RFC 4954).
func (c *Conn) handleAuth(arg string) error {
	if c.client.didAuth {
		return deltasmtp.ErrAlreadyAuthenticated
	}
	parts := strings.Fields(arg)
	switch {
	case len(parts) == 0:
		return deltasmtp.ErrAuthMissingParam
	case len(parts) > 2: // AUTH mechanism [initial-response] (RFC 4954 section 4)
		return deltasmtp.ErrAuthSyntax
	}

	mechanism := strings.ToUpper(parts[0])

	// Is mechanism allowed?
	if !slices.Contains(c.client.mechanisms, mechanism) {
		return deltasmtp.ErrAuthUnknownMechanism
	}

	// Parse client initial response if there is one
	var ir []byte
	if len(parts) > 1 {
		var err error
		ir, err = decodeSASLResponse(parts[1])
		if err != nil {
			return deltasmtp.ErrInvalidBase64
		}
	}

	// The mechanisms are only offered by an AuthSession.
	auth, ok := c.session.(AuthSession)
	if !ok {
		return deltasmtp.ErrAuthUnsupported
	}
	sasl, err := auth.Auth(c.ctx, mechanism)
	if err != nil {
		return c.newStatusError(deltasmtp.ErrAuthTemporaryFailure, err)
	}

	if sasl == nil {
		return deltasmtp.ErrNoAuthHandler
	}

	response := ir
	for {
		challenge, done, err := sasl.Next(response)
		if err != nil {
			return c.newStatusError(deltasmtp.ErrAuthTemporaryFailure, err)
		}

		if done {
			break
		}

		encoded := ""
		if len(challenge) > 0 {
			encoded = base64.StdEncoding.EncodeToString(challenge)
		}
		c.writeStatus(deltasmtp.NewStatus(334, deltasmtp.EnhancedCode{}, encoded))

		c.renewDeadline()
		// Not logged, the responses contain the credentials.
		encoded, err = c.receiver.ReadFullLine()
		if err != nil {
			return err
		}

		if encoded == "*" {
			// https://tools.ietf.org/html/rfc4954#page-4
			return deltasmtp.ErrAuthCancelled
		}

		response, err = decodeSASLResponse(encoded)
		if err != nil {
			return deltasmtp.ErrInvalidBase64
		}
	}

	c.client.didAuth = true
	if c.state == stateEnforceAuthentication {
		c.state = stateGreeted
	}

	return c.reply(deltasmtp.AuthSucceeded)
}
