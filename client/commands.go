package client

import (
	"bytes"
	"crypto/tls"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/deltasmtp/internal/parse"
)

// ChunkingActive reports whether Content and ContentResponse use BDAT instead of DATA.
// With pipelining active, Content doesn't send BDAT, ContentResponse does.
func (c *Client) ChunkingActive() bool {
	_, ok := c.session.ext["CHUNKING"]
	return ok && c.cfg.chunking
}

// Verify checks the validity of an email address on the server.
// If Verify returns nil, the server answered with a 25x code, e.g. 250, 251 or 252
// (RFC 5321 section 3.5.3). With pipelining active VRFY is only sent, the reply
// is read by VerifyResponse.
// 252 means the server can't verify the address but accepts mail for it,
// many servers answer every VRFY with it for security reasons.
// A non-nil return does not necessarily indicate an invalid address.
// An internationalized domain is sent as A-labels unless opts.SMTPUTF8 is set,
// see Rcpt.
//
// A rejection of the server is a *deltasmtp.StatusError.
func (c *Client) Verify(addr string, opts *deltasmtp.VrfyOptions) error {
	// addr is sent as it is, maybe in angle brackets: both or none.
	mailbox, bracketed := strings.CutPrefix(addr, "<")
	mailbox, closed := strings.CutSuffix(mailbox, ">")
	if bracketed != closed {
		return refusedError("smtp: unbalanced angle brackets")
	}
	ascii, err := asciiMailbox(mailbox, opts != nil && opts.SMTPUTF8)
	if err != nil {
		return err
	}
	if ascii != mailbox {
		addr = strings.Replace(addr, mailbox, ascii, 1)
	}
	if err := validatePath(ascii); err != nil {
		return err
	}

	sb := c.cmdBuffer()
	sb.WriteString("VRFY ")
	sb.WriteString(addr)

	if opts != nil && opts.SMTPUTF8 {
		if _, ok := c.session.ext["SMTPUTF8"]; !ok {
			return refusedError("smtp: server does not support SMTPUTF8")
		}
		sb.WriteString(" SMTPUTF8")
	}

	return c.cmdValidBuffer(pipeliningTypeLast, 25)
}

// VerifyResponse reads the reply to the VRFY sent by Verify with pipelining active.
func (c *Client) VerifyResponse() error {
	return c.readResponseValid(25)
}

// Mail issues a MAIL command to the server using the provided email address.
// Without opts.Body, Mail adds the BODY=8BITMIME parameter if the server supports
// the 8BITMIME extension.
// This initiates a mail transaction and is followed by one or more Rcpt calls.
// With pipelining active MAIL is only buffered (sent with the next command that
// ends the group, e.g. DATA, or by Conclude), nil means it was buffered and its
// reply is read by MailResponse, see ExampleClient_pipelining.
//
// If opts is not nil, MAIL arguments provided in the structure will be added
// to the command. Handling of unsupported options depends on the extension:
// REQUIRETLS, SMTPUTF8 and BODY=8BITMIME are refused (ErrRefused), the others
// are left out. A malformed option value is refused with every server, also
// one without the extension.
// An address longer than RFC 5321 section 4.5.3.1 allows (local-part 64, path
// 256 octets) is refused (ErrRefused) without sending anything. An
// internationalized domain is sent as A-labels unless opts.SMTPUTF8 is set, see
// Rcpt.
//
// If server returns an error, it will be of type *deltasmtp.StatusError.
func (c *Client) Mail(from string, opts *deltasmtp.MailOptions) error {
	if opts == nil {
		opts = &deltasmtp.MailOptions{}
	}
	from, err := asciiMailbox(from, opts.SMTPUTF8)
	if err != nil {
		return err
	}
	if err := validatePath(from); err != nil {
		return err
	}
	if err := checkMailOptions(opts); err != nil {
		return err
	}

	sb := c.cmdBuffer()
	sb.WriteString("MAIL FROM:<")
	sb.WriteString(from)
	sb.WriteString(">")
	if err := c.mailBody(sb, opts.Body); err != nil {
		return err
	}
	if opts.Size < 0 { // RFC 1870: size-value = 1*20DIGIT
		return refusedError("smtp: negative message size")
	}
	if _, ok := c.session.ext["SIZE"]; ok && opts.Size > 0 {
		var num [20]byte
		sb.WriteString(" SIZE=")
		sb.Write(strconv.AppendInt(num[:0], opts.Size, 10))
	}
	if opts.RequireTLS {
		if _, ok := c.session.ext["REQUIRETLS"]; !ok {
			return refusedError("smtp: server does not support REQUIRETLS")
		}
		// RFC 8689 section 2: the option is only sent on a TLS session.
		if _, ok := c.session.conn.(*tls.Conn); !ok {
			return refusedError("smtp: REQUIRETLS requires a TLS connection")
		}
		sb.WriteString(" REQUIRETLS")
	}
	if opts.SMTPUTF8 {
		if _, ok := c.session.ext["SMTPUTF8"]; !ok {
			return refusedError("smtp: server does not support SMTPUTF8")
		}
		sb.WriteString(" SMTPUTF8")
	}
	if _, ok := c.session.ext["DSN"]; ok {
		if opts.Return != "" {
			sb.WriteString(" RET=")
			sb.WriteString(string(opts.Return))
		}
		if opts.EnvelopeID != "" {
			sb.WriteString(" ENVID=")
			sb.WriteString(encodeXtext(opts.EnvelopeID))
		}
	}
	// AUTH and XOORG are discarded if the server doesn't support them.
	if _, ok := c.session.ext["AUTH"]; ok && opts.Auth != nil {
		sb.WriteString(" AUTH=")
		if *opts.Auth == "" {
			sb.WriteString("<>") // the identity is unknown (RFC 4954 section 5)
		} else {
			sb.WriteString(encodeXtext(*opts.Auth))
		}
	}
	if _, ok := c.session.ext["XOORG"]; ok && opts.XOORG != nil {
		sb.WriteString(" XOORG=")
		sb.WriteString(encodeXtext(*opts.XOORG))
	}
	if _, ok := c.session.ext["DELIVERBY"]; ok && opts.DeliverBy != nil {
		mailDeliverBy(sb, opts.DeliverBy)
	}
	if _, ok := c.session.ext["MT-PRIORITY"]; ok && opts.MTPriority != nil {
		sb.WriteString(" MT-PRIORITY=")
		sb.WriteString(strconv.Itoa(*opts.MTPriority))
	}
	// Only a MAIL sent sets the transaction's SMTPUTF8, a refused one keeps it.
	c.session.pipelining.smtputf8 = opts.SMTPUTF8
	return c.cmdValidBuffer(pipeliningTypeAnywhere, 250)
}

// checkMailOptions refuses malformed option values, also of extensions the
// server doesn't support: they are mistakes of the caller, refused with every
// server instead of only with the ones supporting the extension.
func checkMailOptions(opts *deltasmtp.MailOptions) error {
	switch opts.Return {
	case deltasmtp.DSNReturnFull, deltasmtp.DSNReturnHeaders, "":
	default:
		return refusedError("smtp: Unknown RET parameter value")
	}
	if opts.EnvelopeID != "" && !parse.IsPrintableASCII(opts.EnvelopeID) {
		return refusedError("smtp: Malformed ENVID parameter value")
	}
	if opts.DeliverBy != nil {
		if err := checkDeliverBy(opts.DeliverBy); err != nil {
			return err
		}
	}
	if opts.MTPriority != nil && (*opts.MTPriority < -9 || *opts.MTPriority > 9) {
		return refusedError("smtp: MT-PRIORITY must be between -9 and 9")
	}
	return nil
}

// checkDeliverBy refuses a malformed BY parameter (RFC 2852).
func checkDeliverBy(by *deltasmtp.DeliverByOptions) error {
	switch by.Mode {
	case deltasmtp.DeliverByReturn:
		if by.Seconds < 1 || by.Seconds > 999999999 {
			return refusedError("smtp: DELIVERBY seconds must be between 1 and 999999999 with return mode")
		}
	case deltasmtp.DeliverByNotify:
		if by.Seconds < -999999999 || by.Seconds > 999999999 {
			return refusedError("smtp: DELIVERBY seconds must be between -999999999 and 999999999 with notify mode")
		}
	default:
		return refusedError("smtp: unknown DELIVERBY mode " + strconv.Quote(string(by.Mode)))
	}
	return nil
}

// mailDeliverBy adds the BY parameter (RFC 2852), checked by checkDeliverBy, to
// the MAIL command in sb.
func mailDeliverBy(sb *bytes.Buffer, by *deltasmtp.DeliverByOptions) {
	var num [20]byte
	sb.WriteString(" BY=")
	sb.Write(strconv.AppendInt(num[:0], int64(by.Seconds), 10))
	sb.WriteString(";")
	sb.WriteString(string(by.Mode))
	if by.Trace {
		sb.WriteString("T")
	}
}

// mailBody adds the BODY parameter for body to the MAIL command in sb. Without a
// body BODY=8BITMIME is sent if the server supports it.
func (c *Client) mailBody(sb *bytes.Buffer, body deltasmtp.BodyType) error {
	_, has8BITMIME := c.session.ext["8BITMIME"]
	switch body {
	case "": // 8BITMIME if possible
		if has8BITMIME {
			sb.WriteString(" BODY=8BITMIME")
		}
	case deltasmtp.Body8BitMIME:
		if !has8BITMIME {
			return refusedError("smtp: server does not support 8BITMIME")
		}
		sb.WriteString(" BODY=8BITMIME")
	case deltasmtp.Body7Bit: // the default without 8BITMIME
		if has8BITMIME {
			sb.WriteString(" BODY=7BIT")
		}
	default:
		return refusedError("smtp: BODY=" + string(body) + " is not supported by the client")
	}
	return nil
}

// MailResponse reads the reply to the MAIL sent by Mail with pipelining active.
func (c *Client) MailResponse() error {
	return c.readResponseValid(250)
}

// Rcpt issues a RCPT command to the server using the provided email address.
// A call to Rcpt must be preceded by a call to Mail and may be followed by
// a Data call or another Rcpt call. With pipelining active RCPT is only buffered
// like MAIL, its reply is read by RcptResponse in the order of the commands.
// ErrPipeliningCongestion means the write buffer is full: read the pending
// replies, then call Rcpt again.
//
// If opts is not nil, RCPT arguments provided in the structure will be added
// to the command. Without DSN or RRVS on the server their options are left out,
// a malformed DSN option is refused (ErrRefused) with every server.
// An address longer than RFC 5321 section 4.5.3.1 allows (local-part 64, path
// 256 octets) is refused (ErrRefused) without sending anything.
//
// Unless the transaction uses SMTPUTF8 (MailOptions.SMTPUTF8 of the last Mail),
// an internationalized domain is sent as A-labels ("bob@bücher.de" as
// "bob@xn--bcher-kva.de", RFC 5890), an invalid one is refused (ErrRefused): RFC
// 5321 only allows ASCII domains without it, also if the server supports
// SMTPUTF8. A non-ASCII local part has no ASCII form, it is sent as it is. With
// SMTPUTF8 the address is sent unchanged.
//
// If server returns an error, it will be of type *deltasmtp.StatusError.
func (c *Client) Rcpt(to string, opts *deltasmtp.RcptOptions) error {
	to, err := asciiMailbox(to, c.session.pipelining.smtputf8)
	if err != nil {
		return err
	}
	if err := validatePath(to); err != nil {
		return err
	}
	if opts != nil {
		if err := checkRcptOptions(opts); err != nil {
			return err
		}
	}
	sb := c.cmdBuffer()
	sb.WriteString("RCPT TO:<")
	sb.WriteString(to)
	sb.WriteString(">")
	if _, ok := c.session.ext["DSN"]; ok && opts != nil {
		rcptDSN(sb, opts, c.session.ext)
	}
	if _, ok := c.session.ext["RRVS"]; ok && opts != nil && !opts.RequireRecipientValidSince.IsZero() {
		sb.WriteString(" RRVS=")
		sb.WriteString(opts.RequireRecipientValidSince.Format(time.RFC3339))
	}
	return c.cmdValidBuffer(pipeliningTypeAnywhere, 25)
}

// RcptResponse reads the reply to the RCPT sent by Rcpt with pipelining active.
func (c *Client) RcptResponse() error {
	return c.readResponseValid(25)
}

// checkRcptOptions refuses malformed option values, also if the server
// doesn't support DSN, see checkMailOptions.
func checkRcptOptions(opts *deltasmtp.RcptOptions) error {
	if len(opts.Notify) != 0 && parse.CheckNotifySet(opts.Notify) != nil {
		return refusedError("smtp: Malformed NOTIFY parameter value")
	}
	if opts.OriginalRecipient == "" {
		return nil
	}
	switch opts.OriginalRecipientType {
	case deltasmtp.DSNAddressTypeRFC822:
		if !parse.IsPrintableASCII(opts.OriginalRecipient) {
			return refusedError("smtp: Illegal address")
		}
	case deltasmtp.DSNAddressTypeUTF8:
		// Invalid UTF-8 can't be encoded (RFC 6533), it isn't replaced.
		if !utf8.ValidString(opts.OriginalRecipient) {
			return refusedError("smtp: ORCPT is not valid UTF-8")
		}
	default:
		return refusedError("smtp: Unknown address type")
	}
	return nil
}

// rcptDSN adds the DSN parameters, checked by checkRcptOptions, to the RCPT
// command in sb.
func rcptDSN(sb *bytes.Buffer, opts *deltasmtp.RcptOptions, ext map[string]string) {
	if len(opts.Notify) != 0 {
		sb.WriteString(" NOTIFY=")
		for i, v := range opts.Notify {
			if i != 0 {
				sb.WriteString(",")
			}
			sb.WriteString(string(v))
		}
	}
	if opts.OriginalRecipient != "" {
		var enc string
		switch opts.OriginalRecipientType {
		case deltasmtp.DSNAddressTypeUTF8:
			if _, ok := ext["SMTPUTF8"]; ok {
				enc = encodeUTF8AddrUnitext(opts.OriginalRecipient)
			} else {
				enc = encodeUTF8AddrXtext(opts.OriginalRecipient)
			}
		default: // RFC822
			enc = encodeXtext(opts.OriginalRecipient)
		}
		sb.WriteString(" ORCPT=")
		sb.WriteString(string(opts.OriginalRecipientType))
		sb.WriteString(";")
		sb.WriteString(enc)
	}
}

// Content issues a DATA or BDAT (preferred if ChunkingActive) command to the
// server and returns a writer for the message, headers and body. size is the size
// of the message, 0 if unknown. The caller has to close the writer before calling
// any more methods on c. A call to Content must be preceded by one or more calls
// to Rcpt.
//
// With pipelining active it returns ErrContentPending: DATA is sent, BDAT
// isn't sent before ContentResponse, which returns the writer.
//
// If server returns an error, it will be of type *deltasmtp.StatusError.
func (c *Client) Content(size int64) (*ContentCloser, error) {
	if c.ChunkingActive() {
		if c.PipeliningActive() {
			return nil, ErrContentPending
		}
		return c.Bdat(size)
	}
	return c.Data()
}

// ContentResponse returns the writer of the message after Content returned
// ErrContentPending: it reads the reply to DATA, or sends BDAT.
func (c *Client) ContentResponse(size int64) (*ContentCloser, error) {
	if c.ChunkingActive() {
		return c.Bdat(size)
	}
	return c.DataResponse()
}

// Data issues a DATA command to the server and returns a writer for the
// message, headers and body. The caller has to close the writer before calling
// any more methods on c. A call to Data must be preceded by one or more calls
// to Rcpt.
//
// Lines have to end with "\r\n". Like Postfix (cleanup_replace_stray_cr_lf),
// a stray CR or LF, not part of a CRLF, is replaced with a space: a client must
// not send it (RFC 5321 section 2.3.8), and a receiver may take it as a line
// end, so content like "\r.\r\n" could end the message early and smuggle
// commands. BDAT sends the message unchanged.
//
// With pipelining active it returns ErrContentPending after sending DATA,
// DataResponse returns the writer.
//
// If server returns an error, it will be of type *deltasmtp.StatusError.
func (c *Client) Data() (*ContentCloser, error) {
	if err := c.cmdValid(pipeliningTypeLast, 354, "DATA"); err != nil {
		return nil, err
	}
	if c.PipeliningActive() {
		return nil, ErrContentPending
	}
	c.dotWriter.Reset(c.sender.Writer)
	return c.newContentCloser(&c.dotWriter), nil
}

// DataResponse reads the reply to the DATA sent by Data with pipelining active
// and returns the writer of the message.
func (c *Client) DataResponse() (*ContentCloser, error) {
	if err := c.readResponseValid(354); err != nil {
		return nil, err
	}
	c.dotWriter.Reset(c.sender.Writer)
	return c.newContentCloser(&c.dotWriter), nil
}

// Bdat returns a writer that sends the message, headers and body, in BDAT
// chunks. With a known size (> 0) the message is a single chunk, writing more or
// fewer bytes fails with ErrContentSize. With size 0 it is buffered and sent in
// chunks of WithChunkingBufferSize; with a negative size, or a chunking buffer
// size of 0 or less, every Write is sent as its own chunk. After a rejected chunk nothing
// more is sent (RFC 3030), every Write and Close return the rejection; the
// connection stays in sync, end the transaction with Reset. A 421 closes the
// connection instead (the server closes it), later calls return
// ErrNotConnected. The caller has to
// close the writer before calling any more methods on c. A call to Bdat must be
// preceded by one or more calls to Rcpt.
//
// If server returns an error, it will be of type *deltasmtp.StatusError.
func (c *Client) Bdat(size int64) (*ContentCloser, error) {
	if c.session.conn == nil {
		return nil, ErrNotConnected
	}
	if c.PipeliningActive() && c.session.pipelining.pending > 0 {
		return nil, ErrPipeliningNoPendingRequired
	}

	if !c.cfg.chunking {
		return nil, refusedError("smtp: chunking is disabled on the client")
	}
	if _, ok := c.session.ext["CHUNKING"]; !ok {
		return nil, refusedError("smtp: server doesn't support chunking")
	}

	// the size is unknown, buffer to send chunks of chunkingBufferSize
	if size == 0 && c.cfg.chunkingBufferSize > 0 {
		buffer := getChunkingBuffer(c.cfg.chunkingBufferSize)

		c.bdatBufferedWriter.Reset(c.sender.Writer, c.bdatReplyFunc(), size, (*buffer)[:c.cfg.chunkingBufferSize])
		cc := c.newContentCloser(&c.bdatBufferedWriter)
		cc.chunkingBuffer = buffer

		return cc, nil
	}

	c.bdatWriter.Reset(c.sender.Writer, c.bdatReplyFunc(), size)
	return c.newContentCloser(&c.bdatWriter), nil
}

// bdatReplyFunc returns the func the BDAT writers read the reply to a chunk
// with. It is bound once, not for every message.
func (c *Client) bdatReplyFunc() func() error {
	if c.bdatReply == nil {
		c.bdatReply = c.receiveBdatReply
	}
	return c.bdatReply
}

// receiveBdatReply reads the reply to a BDAT chunk.
func (c *Client) receiveBdatReply() error {
	return c.receiveResponseValid(250)
}

// Reset sends the RSET command to the server, aborting the current mail
// transaction. With pipelining active RSET is only buffered, it is sent with the
// next command that needs a reply, or by Conclude, and its reply is read by
// ResetResponse.
func (c *Client) Reset() error {
	c.session.pipelining.smtputf8 = false // the transaction ends
	return c.cmdValid(pipeliningTypeAnywhere, 250, "RSET")
}

// ResetResponse reads the reply to the RSET sent by Reset with pipelining active.
func (c *Client) ResetResponse() error {
	return c.readResponseValid(250)
}

// Noop sends the NOOP command to the server. It does nothing but check
// that the connection to the server is okay. With pipelining active NOOP ends
// the command group: it is sent with the buffered commands, nil means it was
// sent, its reply is read by NoopResponse after the replies before it.
func (c *Client) Noop() error {
	return c.cmdValid(pipeliningTypeLast, 250, "NOOP")
}

// NoopResponse reads the reply to the NOOP sent by Noop with pipelining active.
func (c *Client) NoopResponse() error {
	return c.readResponseValid(250)
}

// Quit sends the QUIT command and closes the connection to the server.
// If Quit fails the connection is closed as well. With pipelining active
// the connection is closed by QuitResponse.
func (c *Client) Quit() error {
	if c.session.conn == nil {
		return nil
	}
	if err := c.cmdValid(pipeliningTypeLast, 221, "QUIT"); err != nil {
		_ = c.Close()
		return err
	}

	if c.PipeliningActive() {
		return nil
	}

	return c.Close()
}

// QuitResponse reads the reply to the QUIT sent by Quit with pipelining active
// and closes the connection.
func (c *Client) QuitResponse() error {
	if err := c.readResponseValid(221); err != nil {
		_ = c.Close()
		return err
	}
	return c.Close()
}
