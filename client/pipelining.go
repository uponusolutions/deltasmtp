package client

import (
	"bytes"
	"errors"
)

// pipeliningState is the state of the current command group (RFC 2920).
type pipeliningState struct {
	// pending counts the commands sent whose reply wasn't read yet. An int32,
	// bounded by the write buffer (a full one concludes the group): with the
	// bools it takes a word, session.connected the other, Client keeps its
	// size class.
	pending int32
	// concluded is set once the group ended, e.g. by a command that has to be
	// the last of a group. The pending replies have to be read before the next command.
	concluded bool
	// smtputf8 is set by Mail if the transaction uses SMTPUTF8, Rcpt keeps an
	// internationalized domain then. Not pipelining state: it uses the padding
	// after concluded, Client keeps its size class.
	smtputf8 bool
}

// pipeliningType is where a command may be in a command group (RFC 2920 section 3.1).
type pipeliningType int

const (
	pipeliningTypeForbidden pipeliningType = iota // not pipelined, the reply is read at once
	pipeliningTypeAnywhere                        // anywhere in a group, e.g. MAIL and RCPT
	pipeliningTypeLast                            // ends a group, e.g. DATA and QUIT
)

func (c *Client) consumeResponse() error {
	if !c.PipeliningActive() {
		return ErrPipeliningNotEnabled
	}

	if c.session.pipelining.pending == 0 {
		return ErrPipeliningNothingPending
	}

	// first consume concludes group
	c.session.pipelining.concluded = true
	c.session.pipelining.pending--

	if c.session.pipelining.pending == 0 {
		c.session.pipelining.concluded = false
	}

	return nil
}

// cmdValid sends a command and, unless it is pipelined, returns an error if the
// reply code isn't expectCode.
func (c *Client) cmdValid(pType pipeliningType, expectCode int, message string) error {
	_, _ = c.cmdBuffer().WriteString(message) // never fails
	return c.cmdValidBuffer(pType, expectCode)
}

// cmdBuffer returns the emptied buffer to build a command in, which is sent by
// cmdValidBuffer. The buffer is reused, building a command doesn't allocate.
func (c *Client) cmdBuffer() *bytes.Buffer {
	c.cmdBuf.Reset()
	return &c.cmdBuf
}

// cmdValidBuffer is cmdValid for the command built in cmdBuffer.
func (c *Client) cmdValidBuffer(pType pipeliningType, expectCode int) error {
	if c.session.conn == nil {
		return ErrNotConnected
	}

	c.deadline.Set(c.session.conn, c.cfg.commandTimeout)

	if c.PipeliningActive() {
		// the pending replies of the concluded group have to be read first
		if c.session.pipelining.concluded {
			return ErrPipeliningGroupConcluded
		}
		// RFC 2920
		// Client SMTP implementations MAY elect to operate in a nonblocking
		// fashion, processing server responses immediately upon receipt, even
		// if there is still data pending transmission from the client's
		// previous TCP send operation. If nonblocking operation is not
		// supported, however, client SMTP implementations MUST also check the
		// TCP window size and make sure that each group of commands fits
		// entirely within the window. The window size is usually, but not
		// always, 4K octets.  Failure to perform this check can lead to
		// deadlock conditions.

		// The client doesn't read replies while it writes, so a group must fit into the
		// write buffer: once it is full the group is sent and concluded, the caller reads
		// the pending replies and sends the command again. A command that doesn't fit
		// into the empty buffer is sent anyway. See TestClient_SendMailDirectManyRcptsPipelining.
		if c.cmdBuf.Len()+2 > c.sender.Available() && c.session.pipelining.pending > 0 {
			if err := c.flush(); err != nil {
				return err
			}
			c.session.pipelining.concluded = true
			return ErrPipeliningCongestion
		}
	}

	c.cmdBuf.WriteString("\r\n")
	if _, err := c.sender.Write(c.cmdBuf.Bytes()); err != nil {
		// The buffer was full and flushing it failed, the command may be partly sent.
		_ = c.Close()
		return err
	}

	// Only commands allowed anywhere in a pipelining group stay buffered,
	// all others need their response now or conclude the group.
	if !c.PipeliningActive() || pType != pipeliningTypeAnywhere {
		if err := c.flush(); err != nil {
			return err
		}
	}

	if c.PipeliningActive() && pType > pipeliningTypeForbidden {
		c.session.pipelining.pending++
		if pType == pipeliningTypeLast {
			c.session.pipelining.concluded = true
		}
		return nil
	}

	return c.receiveResponseValid(expectCode)
}

// Conclude sends the pending commands and concludes the current pipelining
// group, the replies have to be read before the next command. Without pending
// commands there is no group to conclude, it does nothing.
// It returns ErrPipeliningNotEnabled if pipelining is not active.
func (c *Client) Conclude() error {
	if c.session.conn == nil {
		return ErrNotConnected
	}

	c.deadline.Set(c.session.conn, c.cfg.commandTimeout)

	if !c.PipeliningActive() {
		return ErrPipeliningNotEnabled
	}
	if c.session.pipelining.pending > 0 {
		// Without a pending reply nothing would clear it again.
		c.session.pipelining.concluded = true
	}
	return c.flush()
}

func (c *Client) readResponseValid(expectCode int) error {
	if err := c.awaitResponse(); err != nil {
		return err
	}
	return c.receiveResponseValid(expectCode)
}

// awaitResponse consumes a pending response and flushes the commands before reading it.
func (c *Client) awaitResponse() error {
	if c.session.conn == nil {
		return ErrNotConnected
	}
	if err := c.consumeResponse(); err != nil {
		return err
	}
	c.deadline.Set(c.session.conn, c.cfg.commandTimeout)
	// Probably already flushed if the group has ended.
	return c.flush()
}

// ClearResponses consumes all pending responses from pipelining. A 421 reply is
// returned without reading further, the connection is closed (e.g. Postfix after
// too many errors). A 354 reply to DATA means the server waits for the message,
// the connection is closed as well and ErrDataDiscarded returned: anything sent
// next would be taken as the message.
func (c *Client) ClearResponses() error {
	if !c.PipeliningActive() {
		return ErrPipeliningNotEnabled
	}

	for range c.session.pipelining.pending {
		if err := c.awaitResponse(); err != nil {
			return err
		}
		status, err := c.receiveResponse()
		if err != nil {
			return err
		}
		switch status.Code {
		case 421:
			return status.Err()
		case 354:
			return errors.Join(ErrDataDiscarded, c.Close())
		}
	}
	return nil
}

// PipeliningActive reports whether commands are pipelined: the client is
// connected, the server supports PIPELINING and it isn't disabled by
// WithEnablePIPELINING.
func (c *Client) PipeliningActive() bool {
	return c.hasExt("PIPELINING") && c.cfg.pipelining && c.session.conn != nil
}

// pendingReplies reports whether pipelined replies are pending, a command that
// can't be pipelined returns ErrPipeliningNoPendingRequired then: its reply
// would be read as one of them.
func (c *Client) pendingReplies() bool {
	return c.PipeliningActive() && c.session.pipelining.pending > 0
}
