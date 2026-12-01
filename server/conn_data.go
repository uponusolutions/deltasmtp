package server

import (
	"context"
	"errors"
	"io"
	"math"
	"unicode/utf8"

	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/deltasmtp/internal/deadline"
	"github.com/uponusolutions/deltasmtp/internal/smtpreader"
)

// messageReader holds the readers of the message content. They are reused for
// every message of a session, so receiving a message doesn't allocate them.
type messageReader struct {
	dot     smtpreader.Dot
	bdat    smtpreader.Bdat
	isBdat  bool // open returns bdat instead of dot
	started bool // DATA: the 354 reply was sent and dot is set up
	closed  bool // BDAT: the transfer failed, no further chunk is read

	// Bound to the Conn by bindMessageFuncs, the same funcs serve every
	// message of the session instead of new closures for each.
	open        func() io.Reader               // passed to Session.Data
	nextCommand func() (string, string, error) // reads the next BDAT command
}

// handleData receives a message with DATA (RFC 5321 section 4.1.1.4).
func (c *Conn) handleData(arg string) error {
	// at least a single recipient needs to be set
	if len(c.tx.Rcpts) == 0 {
		return deltasmtp.ErrNoRecipients
	}

	if arg != "" {
		return deltasmtp.ErrDataArgs
	}
	if c.tx.MailOptions.Body == deltasmtp.BodyBinaryMIME {
		return deltasmtp.ErrDataBINARYMIME
	}

	c.bindMessageFuncs()
	c.data.isBdat = false
	c.data.started = false

	o := c.server.observer
	if o == nil {
		return c.receiveData(c.ctx, c.data.open)
	}
	timer := c.messageTimer()
	ctx := o.MessageStart(c.ctx, c, &c.tx)
	err := ErrPanic // until receiveData returns: a panic of Session.Data ends the message too
	defer func() {
		var size int64
		if c.data.started { // otherwise dot holds the previous message
			size = c.data.dot.Received()
		}
		o.MessageEnd(ctx, c, size, timer.transfer(), err)
	}()
	err = c.receiveData(ctx, timer.open)
	return err
}

// receiveData receives the message of DATA with ctx and open passed to
// Session.Data, ends the transaction and replies. It returns nil only if the
// message was accepted.
func (c *Conn) receiveData(ctx context.Context, open func() io.Reader) error {
	uuid, err := c.session.Data(ctx, &c.tx, open)

	// an error which isn't a rejection will always terminate the connection
	if _, ok := rejection(err); err != nil && !ok {
		return err
	}

	// Make sure all the data has been consumed, regardless of what the backend
	// returned. The reader's errors are sticky, so this also detects one the
	// backend swallowed: the message isn't accepted then.
	if c.data.started {
		if err := discardRest(&c.data.dot); err != nil {
			return err
		}
	}

	// Without a 354 the client sent no message, a rejected DATA command leaves the transaction open.
	if !c.data.started {
		if err == nil {
			// Accepting would confirm a message that was never received.
			c.logger().ErrorContext(c.ctx, "Session.Data returned nil without reading the message")
			err = deltasmtp.ErrDataNotRead
		}
		return err
	}

	// RFC 5321 4.1.1.4: the end of mail data ends the transaction, whether the message
	// was accepted or rejected. Keeping it would leave sender and recipients behind,
	// a following MAIL is refused and a pipelined RCPT/DATA reuses the old envelope.
	if resetErr := c.reset(); resetErr != nil {
		return resetErr
	}
	if err != nil {
		return err
	}
	return c.reply(c.accepted(uuid))
}

// errBdatDiscarded ends the BDAT reader after a rejection, see nextBdatCommand.
var errBdatDiscarded = errors.New("smtp: BDAT transfer discarded")

// discardRest reads and discards what the backend left of a message from r. It
// returns an error ending the session if the connection is out of sync: the
// message is too large (the rest isn't read) or couldn't be read (I/O error,
// timeout, connection lost). Otherwise the next command follows, e.g. after a
// malformed BDAT line, RSET or QUIT instead of the next chunk.
func discardRest(r io.Reader) error {
	_, err := io.Copy(io.Discard, r)
	switch {
	case err == nil, errors.Is(err, errBdatDiscarded),
		errors.Is(err, deltasmtp.ErrBDATReset), errors.Is(err, deltasmtp.ErrBDATQuit):
		return nil
	case errors.Is(err, deltasmtp.ErrDataTooLarge):
		return errMessageTooLarge
	case deltasmtp.IsStatusError(err): // the command line was read, e.g. 501 malformed BDAT
		return nil
	}
	return err
}

// discardBdat discards a BDAT chunk that isn't processed. Like a processed
// chunk, it is limited to the maximum message size. A larger chunk isn't read,
// it stays on the wire and the connection must be closed.
func (c *Conn) discardBdat(size int64) error {
	if c.server.maxMessageBytes > 0 && size > c.server.maxMessageBytes {
		return errMessageTooLarge
	}
	// A chunk size can exceed int on 32-bit platforms, discard it in steps.
	for size > 0 {
		step := min(size, math.MaxInt32)
		if _, err := c.receiver.Discard(int(step)); err != nil {
			return err
		}
		size -= step
	}
	return nil
}

// handleBdat receives a message with BDAT (RFC 3030), or rejects the command
// after discarding its chunk: the chunk is on the wire even if the command is
// malformed or out of sequence, read as commands it would put the connection
// out of sync. A size that can't be parsed (smtpreader.OutOfSyncError) ends
// the session.
func (c *Conn) handleBdat(arg string) error {
	size, last, err := smtpreader.BdatArg(arg)
	malformed := false
	switch {
	case err != nil:
		if _, outOfSync := err.(smtpreader.OutOfSyncError); outOfSync { //nolint:errorlint // returned unwrapped
			return err
		}
		malformed = true
	case !c.server.enableCHUNKING:
		err = deltasmtp.ErrCHUNKINGNotImplemented
	case c.state != stateMail:
		err = deltasmtp.ErrBadSequence
	case len(c.tx.Rcpts) == 0: // at least a single recipient needs to be set
		err = deltasmtp.ErrNoRecipients
	default:
	}

	// The whole transfer, all chunks until LAST (or the discarded chunk), has to
	// finish within the data timeout. The BDAT lines between chunks are read
	// without renewing the deadline.
	c.setDataDeadline()
	if err != nil {
		if discardErr := c.discardBdat(size); discardErr != nil {
			return discardErr
		}
		// RFC 3030: after a negative reply to BDAT the transaction failed. A
		// malformed first chunk ends it, or a LAST chunk pipelined after it
		// would be accepted as the whole message. Without CHUNKING BDAT is
		// only rejected, the transaction goes on. Like RSET: a failing
		// Session.Reset is the only reply.
		if malformed && c.server.enableCHUNKING && c.state == stateMail {
			if resetErr := c.reset(); resetErr != nil {
				return resetErr
			}
		}
		return err
	}

	c.bindMessageFuncs()
	c.data.isBdat = true
	c.data.closed = false
	c.data.bdat.Reset(size, last, c.server.maxMessageBytes, c.receiver, c.data.nextCommand)

	o := c.server.observer
	if o == nil {
		queueid, err := c.session.Data(c.ctx, &c.tx, c.data.open)
		return c.finishBdat(queueid, err)
	}
	timer := c.messageTimer()
	ctx := o.MessageStart(c.ctx, c, &c.tx)
	outcome := ErrPanic // until finishBdat returns: a panic of Session.Data ends the message too
	defer func() { o.MessageEnd(ctx, c, c.data.bdat.Received(), timer.transfer(), outcome) }()
	queueid, err := c.session.Data(ctx, &c.tx, timer.open)
	err = c.finishBdat(queueid, err)
	outcome = c.bdatOutcome(err)
	return err
}

// bdatOutcome returns the outcome of a BDAT transfer for Observer.MessageEnd, err
// returned by finishBdat: the client ending it with RSET or QUIT instead of the
// next chunk is deltasmtp.ErrBDATReset or deltasmtp.ErrBDATQuit.
func (c *Conn) bdatOutcome(err error) error {
	switch {
	case err == nil && errors.Is(c.data.bdat.Err(), deltasmtp.ErrBDATReset):
		return deltasmtp.ErrBDATReset // replied 250, but nothing was accepted
	case errors.Is(err, errQuit):
		return deltasmtp.ErrBDATQuit // finishBdat returns errQuit only for it
	default:
		return err
	}
}

// finishBdat ends the BDAT transfer after Session.Data returned queueid and err:
// the rest of the message is discarded, the transaction reset and the reply
// returned or written.
func (c *Conn) finishBdat(queueid string, err error) error {
	// The error of the reader is sticky, a backend can't hide it: a message the
	// reader failed on isn't accepted, and RSET or QUIT read instead of the next
	// chunk is handled even if the backend returned another error.
	if err != nil {
		// an error which isn't a rejection will always terminate the connection
		if _, isRejection := rejection(err); !isRejection && !isBdatEnd(err) && !isBdatEnd(c.data.bdat.Err()) {
			return err
		}
		// read anything left to continue after this failure
		// https://www.rfc-editor.org/rfc/rfc3030.html
		// If a 5XX or 4XX code is received by the sender-SMTP in response to a BDAT
		// chunk, the transaction should be considered failed and the sender-
		// SMTP MUST NOT send any additional BDAT segments.  If the receiver-
		// SMTP has declared support for command pipelining [PIPE], the receiver
		// SMTP MUST be prepared to accept and discard additional BDAT chunks
		// already in the pipeline after the failed BDAT.
		c.data.closed = true
	}

	// Make sure all the data has been consumed, regardless of what the backend
	// returned.
	if err := discardRest(&c.data.bdat); err != nil {
		return err
	}

	// Read after discarding: a backend that returned without reading the whole
	// message didn't see what came instead of the next chunk, e.g. RSET, QUIT or a
	// malformed BDAT line. The message isn't accepted then.
	if readerErr := c.data.bdat.Err(); err == nil || isBdatEnd(readerErr) {
		err = readerErr
	}
	smtpErr, isRejection := rejection(err)
	reset := errors.Is(err, deltasmtp.ErrBDATReset)
	switch {
	case errors.Is(err, deltasmtp.ErrBDATQuit): // the session ends, Session.Close follows
		return errQuit
	case err != nil && !isRejection && !reset:
		return err
	default:
	}

	// Like RSET and DATA: reset first, a failing Session.Reset is the only reply.
	if resetErr := c.reset(); resetErr != nil {
		return resetErr
	}
	switch {
	case reset:
		return c.reply(deltasmtp.Reset)
	case err != nil:
		// Replied after the data is discarded to prevent a deadlock with pipelining.
		// Returned to run like any rejection, which counts it (WithMaxErrors).
		return smtpErr
	default:
		return c.reply(c.accepted(queueid))
	}
}

// isBdatEnd reports whether err is the client ending a BDAT transfer with RSET or QUIT.
func isBdatEnd(err error) bool {
	return errors.Is(err, deltasmtp.ErrBDATReset) || errors.Is(err, deltasmtp.ErrBDATQuit)
}

// bindMessageFuncs binds the funcs of c.data on the first message, they serve
// every message of the session.
func (c *Conn) bindMessageFuncs() {
	if c.data.open == nil {
		c.data.open = c.messageContent
		c.data.nextCommand = c.nextBdatCommand
	}
}

// messageContent returns the reader of the message. For DATA the 354 reply is
// sent on the first call, a backend that never calls it rejects the message
// before the client sends it.
func (c *Conn) messageContent() io.Reader {
	if c.data.isBdat {
		return &c.data.bdat
	}
	if !c.data.started {
		c.data.started = true
		// We have recipients, go to accept data
		c.writeStatus(deltasmtp.StartMailInput)
		c.setDataDeadline()
		c.data.dot.Reset(c.receiver.Reader, c.server.maxMessageBytes)
	}
	return &c.data.dot
}

// nextBdatCommand reads the BDAT command of the next chunk after replying to
// the previous one.
func (c *Conn) nextBdatCommand() (cmd string, arg string, err error) {
	// After a rejection the rest is discarded, no further chunk is read.
	if c.data.closed {
		return "", "", errBdatDiscarded
	}
	// the reply between chunks isn't limited by the data deadline
	deadline.SetWrite(c.conn, c.server.commandTimeout)
	c.writeStatus(deltasmtp.BDATContinue)
	return c.nextCommand()
}

// accepted returns the reply for an accepted message and resets the error
// count (see WithMaxErrors).
func (c *Conn) accepted(queueid string) *deltasmtp.Status {
	c.errors = 0
	if queueid != "" {
		// A reply line has at most 512 octets with CRLF (RFC 5321 section
		// 4.5.3.1.5), a longer queue id is cut, not within a UTF-8 character.
		const prefix = "250 2.0.0 OK: queued as "
		if maxID := 512 - len(prefix) - len("\r\n"); len(queueid) > maxID {
			cut := maxID - len("...")
			for cut > 0 && !utf8.RuneStart(queueid[cut]) {
				cut--
			}
			queueid = queueid[:cut] + "..."
		}
		return deltasmtp.NewStatus(250, deltasmtp.EnhancedCode{2, 0, 0}, "OK: queued as "+queueid)
	}
	return deltasmtp.Queued
}
