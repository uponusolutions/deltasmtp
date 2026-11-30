package client

import (
	"encoding/base64"
	"errors"
	"strings"

	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/go-sasl"
)

// Auth authenticates a client using the provided authentication mechanism.
// Only servers that advertise the AUTH extension support this function.
//
// A rejection of the server is a *deltasmtp.StatusError.
func (c *Client) Auth(saslClient sasl.Client) error {
	if c.PipeliningActive() && c.session.pipelining.pending > 0 {
		return ErrPipeliningNoPendingRequired
	}

	if saslClient == nil {
		return refusedError("smtp: SASL client is missing")
	}

	encoding := base64.StdEncoding
	mech, resp, err := saslClient.Start()
	if err != nil {
		return err
	}
	var resp64 []byte
	if len(resp) > 0 {
		resp64 = make([]byte, encoding.EncodedLen(len(resp)))
		encoding.Encode(resp64, resp)
	} else if resp != nil {
		resp64 = []byte{'='}
	}

	var status *deltasmtp.Status

	// 512 - len("AUTH") - 2 * len(" ") - len(\r\n)
	if len(mech)+len(resp64) > 504 || len(resp64) == 0 {
		// The initial response (if any) does not fit in the 512-octet command line (RFC 5321
		// section 4.5.3.1.4), so send it as the reply to the first challenge instead
		// (RFC 4954 section 4). https://github.com/emersion/go-smtp/issues/301
		status, err = c.cmd(0, "AUTH "+mech)
		if err == nil && status.Code == 334 && len(resp64) > 0 {
			// The server must ask for the initial response with an empty challenge;
			// anything else would make us drop the initial response, so abort.
			if strings.Join(status.Lines, "") != "" {
				return c.authAbort(errors.New("smtp: server sent a challenge instead of asking for the initial response"))
			}
			status, err = c.cmd(0, string(resp64))
		}
	} else {
		status, err = c.cmd(0, "AUTH "+mech+" "+string(resp64))
	}

	if err != nil {
		return err
	}

	for {
		switch status.Code {
		case 334:
			msg, err := encoding.DecodeString(strings.Join(status.Lines, "\n"))
			if err != nil { // the challenge isn't base64, cancel the exchange
				return c.authAbort(err)
			}
			resp, err = saslClient.Next(msg)
			if err != nil {
				return c.authAbort(err)
			}
			resp64 = make([]byte, encoding.EncodedLen(len(resp)))
			encoding.Encode(resp64, resp)
			status, err = c.cmd(0, string(resp64))
			if err != nil {
				return err
			}
		case 235:
			return nil
		default:
			// e.g. 535 for wrong credentials, every reply other than 334
			// and 235 ends the exchange.
			return status.Err()
		}
	}
}

func (c *Client) authAbort(err error) error {
	// The server answers the cancellation "*" with 501 (RFC 4954 section 4).
	if errAbort := c.cmdValid(pipeliningTypeForbidden, 501, "*"); errAbort != nil {
		err = errors.Join(err, errAbort)
	}
	return err
}
