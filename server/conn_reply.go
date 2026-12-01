package server

import (
	"errors"
	"log/slog"
	"strings"

	"github.com/uponusolutions/deltasmtp"
)

// reply writes the positive reply to a command with a fresh deadline, e.g.
// after a DATA or BDAT transfer, and returns nil.
func (c *Conn) reply(status *deltasmtp.Status) error {
	c.renewDeadline()
	c.writeStatus(status)
	return nil
}

func (c *Conn) writeStatus(status *deltasmtp.Status) {
	c.logger().LogAttrs(c.ctx, slog.LevelDebug, "write status", slog.Any("status", status))

	_, err := status.WriteTo(c.sender)
	c.flushReply(err)
}

// writeOK writes the single line reply "250 2.0.0 " followed by the parts of
// text. Unlike writeStatus it needs neither a Status nor the joined text, the
// replies to MAIL and RCPT, which name the address, don't allocate.
func (c *Conn) writeOK(text ...string) {
	// Like reply, the reply gets a fresh deadline after
	// the session handled the command.
	c.renewDeadline()

	if logger := c.logger(); logger.Enabled(c.ctx, slog.LevelDebug) {
		logger.LogAttrs(c.ctx, slog.LevelDebug, "write status",
			slog.Any("status", deltasmtp.NewStatus(250, deltasmtp.EnhancedCode{2, 0, 0}, strings.Join(text, ""))))
	}

	b := append(c.sender.AvailableBuffer(), "250 2.0.0 "...)
	for _, t := range text {
		b = append(b, t...)
	}
	b = append(b, '\r', '\n')

	_, err := c.sender.Write(b)
	c.flushReply(err)
}

// flushReply finishes writing a reply, err is the error of writing it.
func (c *Conn) flushReply(err error) {
	// PIPELINING (RFC 2920): if the next command is buffered already, the client
	// doesn't wait for this reply, it is sent with the reply to a later command.
	if err == nil && c.receiver.Buffered() == 0 {
		err = c.sender.Flush()
	}

	// A failed write (e.g. write timeout) loses the reply, the session can't go on.
	// Closing the connection makes the next read fail and ends the session.
	if err != nil {
		_ = c.conn.Close()
	}
}

// newStatusError returns err if it is a rejection, otherwise it logs err and returns status.
func (c *Conn) newStatusError(status *deltasmtp.StatusError, err error) *deltasmtp.StatusError {
	if smtpErr, ok := rejection(err); ok {
		return smtpErr
	}
	c.logger().ErrorContext(c.ctx, status.Status().Text(), slog.Any("err", err))
	return status
}

// rejection returns err as reply if it is a *deltasmtp.StatusError with a negative
// reply. A positive one returned as error isn't a rejection, it is handled like
// any other error.
func rejection(err error) (*deltasmtp.StatusError, bool) {
	smtpErr, ok := errors.AsType[*deltasmtp.StatusError](err)
	return smtpErr, ok && smtpErr.Code >= 400
}
