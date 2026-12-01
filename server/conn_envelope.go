package server

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/deltasmtp/internal/parse"
)

// handleMail starts a mail transaction (MAIL FROM).
func (c *Conn) handleMail(arg string) error {
	// RFC 9422: every MAIL command counts, regardless of whether it succeeds.
	c.transactions++
	if c.server.maxTransactions > 0 && c.transactions > c.server.maxTransactions {
		return errTooManyTransactions
	}

	arg, ok := parse.CutPrefixFold(arg, "FROM:")
	if !ok {
		return deltasmtp.ErrMailSyntax
	}

	p := parse.Parser{S: strings.TrimSpace(arg)}
	from, err := p.ReversePath()
	if err != nil {
		return c.newStatusError(deltasmtp.ErrMailSyntax, err)
	}
	var argsBuf [8]parse.Arg
	args, err := parse.Args(argsBuf[:0], p.S)
	if err != nil {
		return c.newStatusError(deltasmtp.ErrMailParams, err)
	}

	opts := &deltasmtp.MailOptions{}

	c.resetTx()
	for _, arg := range args {
		if err := c.mailParam(opts, arg); err != nil {
			return err
		}
	}

	if !opts.SMTPUTF8 && !parse.IsASCII(from) {
		return deltasmtp.ErrNonASCIISender
	}

	// The null reverse-path is not an address.
	if from != "" {
		if err := c.validateAddress(from, deltasmtp.ErrSenderNotAccepted); err != nil {
			return err
		}
	}

	if err := c.session.Mail(c.ctx, from, opts); err != nil {
		return c.newStatusError(deltasmtp.ErrMailNotAccepted, err)
	}
	c.tx.From, c.tx.MailOptions = from, opts

	c.state = stateMail
	c.writeOK("Roger, accepting mail from <", from, ">")
	return nil
}

// mailParam applies a MAIL parameter (RFC 5321 section 4.1.1.11) to opts or
// rejects it.
func (c *Conn) mailParam(opts *deltasmtp.MailOptions, arg parse.Arg) error {
	switch arg.Key {
	case "SIZE":
		size, err := strconv.ParseUint(arg.Value, 10, 63)
		if err != nil {
			return deltasmtp.ErrMalformedSize
		}

		if c.server.maxMessageBytes > 0 && int64(size) > c.server.maxMessageBytes {
			return deltasmtp.ErrDataTooLarge
		}

		opts.Size = int64(size)
	case "XOORG":
		if !c.server.enableXOORG {
			return deltasmtp.ErrXOORGNotImplemented
		}
		value, err := decodeXtext(arg.Value)
		if err != nil || value == "" {
			return deltasmtp.ErrMalformedXOORG
		}
		opts.XOORG = &value
	case "SMTPUTF8":
		return flagParam(&opts.SMTPUTF8, c.server.enableSMTPUTF8, arg.Value,
			deltasmtp.ErrSMTPUTF8NotImplemented, deltasmtp.ErrMalformedSMTPUTF8)
	case "REQUIRETLS":
		return flagParam(&opts.RequireTLS, c.server.enableREQUIRETLS, arg.Value,
			deltasmtp.ErrREQUIRETLSNotImplemented, deltasmtp.ErrMalformedREQUIRETLS)
	case "BODY":
		value := strings.ToUpper(arg.Value)
		switch deltasmtp.BodyType(value) {
		case deltasmtp.BodyBinaryMIME:
			if !c.server.enableBINARYMIME {
				return deltasmtp.ErrBINARYMIMENotImplemented
			}
		case deltasmtp.Body7Bit, deltasmtp.Body8BitMIME:
			// This space is intentionally left blank
		default:
			return deltasmtp.ErrUnknownBody
		}
		opts.Body = deltasmtp.BodyType(value)
	case "RET":
		if !c.server.enableDSN {
			return deltasmtp.ErrRETNotImplemented
		}
		value := strings.ToUpper(arg.Value)
		switch deltasmtp.DSNReturn(value) {
		case deltasmtp.DSNReturnFull, deltasmtp.DSNReturnHeaders:
			// This space is intentionally left blank
		default:
			return deltasmtp.ErrUnknownRET
		}
		opts.Return = deltasmtp.DSNReturn(value)
	case "ENVID":
		if !c.server.enableDSN {
			return deltasmtp.ErrENVIDNotImplemented
		}
		value, err := decodeXtext(arg.Value)
		if err != nil || value == "" || !parse.IsPrintableASCII(value) {
			return deltasmtp.ErrMalformedENVID
		}
		opts.EnvelopeID = value
	case "AUTH":
		value, err := decodeXtext(arg.Value)
		if err != nil || value == "" {
			return deltasmtp.ErrMalformedAUTH
		}
		if value == "<>" {
			value = ""
		} else {
			p := parse.Parser{S: value}
			value, err = p.Mailbox()
			if err != nil || p.S != "" {
				return deltasmtp.ErrMalformedAUTHMailbox
			}
		}
		// RFC 4954 section 5: without authentication the server behaves as if
		// AUTH=<> was given, the client can't assert the submitter.
		if !c.client.didAuth {
			value = ""
		}
		opts.Auth = &value
	case "BY":
		return mailBY(c.server, opts, arg.Value)
	case "MT-PRIORITY":
		return mailMTPRIORITY(c.server, opts, arg.Value)
	default:
		return deltasmtp.ErrUnknownMailArg
	}
	return nil
}

// flagParam sets flag for a parameter without a value, e.g. SMTPUTF8. It is
// rejected with notImplemented if the extension isn't enabled, with malformed
// if it has a value.
func flagParam(flag *bool, enabled bool, value string, notImplemented, malformed *deltasmtp.StatusError) error {
	if !enabled {
		return notImplemented
	}
	if value != "" {
		return malformed
	}
	*flag = true
	return nil
}

func mailBY(server *Server, opts *deltasmtp.MailOptions, value string) error {
	if !server.enableDELIVERBY {
		return deltasmtp.ErrDELIVERBYNotImplemented
	}
	deliverBy := parseDeliverByArgument(value)
	if deliverBy == nil {
		return deltasmtp.ErrMalformedBY
	}
	if server.minimumDeliverInSeconds != 0 &&
		deliverBy.Mode == deltasmtp.DeliverByReturn &&
		deliverBy.Seconds < server.minimumDeliverInSeconds {
		return deltasmtp.ErrBYBelowMinimum
	}
	opts.DeliverBy = deliverBy
	return nil
}

// validateAddress calls the address validator of the server, if set. An error
// that isn't a negative *deltasmtp.StatusError is replaced by rejected, e.g. a
// 553 (mailbox name not allowed, RFC 5321 section 4.2.2).
func (c *Conn) validateAddress(addr string, rejected *deltasmtp.StatusError) error {
	if c.server.addressValidator == nil {
		return nil
	}

	err := c.server.addressValidator(addr)
	if err == nil {
		return nil
	}

	return c.newStatusError(rejected, err)
}

func mailMTPRIORITY(server *Server, opts *deltasmtp.MailOptions, value string) error {
	if !server.enableMTPRIORITY {
		return deltasmtp.ErrMTPRIORITYNotImplemented
	}
	mtPriority, err := strconv.Atoi(value)
	if err != nil {
		return deltasmtp.ErrMalformedMTPRIORITY
	}
	if mtPriority < -9 || mtPriority > 9 {
		return deltasmtp.ErrMTPRIORITYOutOfRange
	}
	opts.MTPriority = &mtPriority
	return nil
}

// handleRcpt adds a recipient to the transaction (RCPT TO).
func (c *Conn) handleRcpt(arg string) error {
	arg, ok := parse.CutPrefixFold(arg, "TO:")
	if !ok {
		return deltasmtp.ErrRcptSyntax
	}

	p := parse.Parser{S: strings.TrimSpace(arg)}
	recipient, err := p.Path()
	if err != nil {
		return pathError(err, deltasmtp.ErrRcptSyntax)
	}
	if !c.tx.MailOptions.SMTPUTF8 && !parse.IsASCII(recipient) {
		return deltasmtp.ErrNonASCIIRecipient
	}

	if err := c.validateAddress(recipient, deltasmtp.ErrRcptAddressNotAccepted); err != nil {
		return err
	}

	if c.server.maxRecipients > 0 && len(c.tx.Rcpts) >= c.server.maxRecipients {
		// Not counted for WithMaxErrors: a client that doesn't know the limit
		// (no LIMITS) pipelines further recipients and sends them later (RFC 5321
		// section 4.5.3.1.10), like Postfix's smtpd_recipient_overshoot_limit.
		return uncountedError{(*deltasmtp.StatusError)(deltasmtp.NewStatus(452, deltasmtp.EnhancedCode{4, 5, 3},
			fmt.Sprintf("Maximum limit of %v recipients reached", c.server.maxRecipients),
		))}
	}

	var argsBuf [8]parse.Arg
	args, err := parse.Args(argsBuf[:0], p.S)
	if err != nil {
		return c.newStatusError(deltasmtp.ErrRcptParams, err)
	}

	opts := &deltasmtp.RcptOptions{}
	for _, arg := range args {
		if err := c.rcptParam(opts, arg); err != nil {
			return err
		}
	}

	if err := c.session.Rcpt(c.ctx, recipient, opts); err != nil {
		return c.newStatusError(deltasmtp.ErrRcptNotAccepted, err)
	}

	c.tx.Rcpts = append(c.tx.Rcpts, Recipient{To: recipient, Options: opts})
	c.errors = 0 // see WithMaxErrors
	c.writeOK("I'll make sure <", recipient, "> gets this")
	return nil
}

// rcptParam applies a RCPT parameter (RFC 5321 section 4.1.1.11) to opts or
// rejects it.
func (c *Conn) rcptParam(opts *deltasmtp.RcptOptions, arg parse.Arg) error {
	switch arg.Key {
	case "NOTIFY":
		return rcptNotify(c.server, opts, arg.Value)
	case "ORCPT":
		return rcptORCPT(c.server, opts, arg.Value)
	case "RRVS":
		return rcptRRVS(c.server, opts, arg.Value)
	default:
		return deltasmtp.ErrUnknownRcptArg
	}
}

func rcptNotify(server *Server, opts *deltasmtp.RcptOptions, value string) error {
	if !server.enableDSN {
		return deltasmtp.ErrNOTIFYNotImplemented
	}
	notify := []deltasmtp.DSNNotify{}
	for val := range strings.SplitSeq(value, ",") {
		notify = append(notify, deltasmtp.DSNNotify(strings.ToUpper(val)))
	}
	if err := parse.CheckNotifySet(notify); err != nil {
		return deltasmtp.ErrMalformedNOTIFY
	}
	opts.Notify = notify
	return nil
}

func rcptORCPT(server *Server, opts *deltasmtp.RcptOptions, value string) error {
	if !server.enableDSN {
		return deltasmtp.ErrORCPTNotImplemented
	}
	aType, aAddr, err := decodeTypedAddress(value)
	if err != nil || aAddr == "" {
		return deltasmtp.ErrMalformedORCPT
	}
	opts.OriginalRecipientType = aType
	opts.OriginalRecipient = aAddr
	return nil
}

func rcptRRVS(server *Server, opts *deltasmtp.RcptOptions, value string) error {
	if !server.enableRRVS {
		return deltasmtp.ErrRRVSNotImplemented
	}
	value, _, _ = strings.Cut(value, ";") // discard the no-support action
	rrvsTime, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return deltasmtp.ErrMalformedRRVS
	}
	opts.RequireRecipientValidSince = rrvsTime
	return nil
}

// pathError returns the rejection of a path the parser failed on with err:
// deltasmtp.ErrPathTooLong for a too long one, otherwise syntax.
func pathError(err error, syntax *deltasmtp.StatusError) error {
	if errors.Is(err, deltasmtp.ErrPathTooLong) {
		return deltasmtp.ErrPathTooLong
	}
	return syntax
}

func (c *Conn) handleVrfy(arg string) error {
	p := parse.Parser{S: strings.TrimSpace(arg)}
	vrfy, err := p.Path()
	if err != nil {
		return pathError(err, deltasmtp.ErrVrfySyntax)
	}
	var argsBuf [8]parse.Arg
	args, err := parse.Args(argsBuf[:0], p.S)
	if err != nil {
		return c.newStatusError(deltasmtp.ErrVrfyParams, err)
	}

	opts := &deltasmtp.VrfyOptions{}

	for _, arg := range args {
		// SMTPUTF8 is the only VRFY parameter (RFC 6531 section 3.7.4.2).
		if arg.Key != "SMTPUTF8" {
			return deltasmtp.ErrUnknownVrfyArg
		}
		err := flagParam(&opts.SMTPUTF8, c.server.enableSMTPUTF8, arg.Value,
			deltasmtp.ErrSMTPUTF8NotImplemented, deltasmtp.ErrMalformedSMTPUTF8)
		if err != nil {
			return err
		}
	}
	if !opts.SMTPUTF8 && !parse.IsASCII(vrfy) {
		return deltasmtp.ErrUTF8ReplyRequired
	}

	if err := c.validateAddress(vrfy, deltasmtp.ErrVrfyAddressNotAccepted); err != nil {
		return err
	}

	status := deltasmtp.VRFY
	if s, ok := c.session.(VerifySession); ok {
		st, err := s.Verify(c.ctx, vrfy, opts)
		if err != nil {
			return err
		}
		if st != nil {
			status = st
		}
	}
	if status.Code >= 400 {
		// A rejection has to be returned as error, see VerifySession.
		return fmt.Errorf("smtp: Verify returned the negative status %d without error", status.Code)
	}
	return c.reply(status)
}
