package server

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"

	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/deltasmtp/internal/deadline"
	"github.com/uponusolutions/deltasmtp/internal/parse"
	"github.com/uponusolutions/deltasmtp/internal/smtpreader"
	"github.com/uponusolutions/deltasmtp/internal/smtpwriter"
)

// errMessageTooLarge is returned by the DATA and BDAT handlers if the message
// exceeded the maximum message size. The payload remaining on the wire was not
// consumed, so the connection is out of sync and must be closed.
var errMessageTooLarge = errors.New("smtp: maximum message size exceeded")

// errTooManyTransactions is returned by the MAIL handler if the client exceeded
// the transactions per session, it can only continue in a new session.
var errTooManyTransactions = errors.New("smtp: maximum transactions exceeded")

// errTooManyErrors is returned by run if the client exceeded the rejected
// commands per session.
var errTooManyErrors = errors.New("smtp: maximum errors exceeded")

// errQuit is returned by a handler if the client sent QUIT, the session ends
// with the 221 reply.
var errQuit = errors.New("smtp: client quit")

// errClosing is returned by run after a 421 reply was sent, the connection is
// closed without another reply.
var errClosing = errors.New("smtp: closed after a 421 reply")

// uncountedError is a rejection that isn't counted for WithMaxErrors, e.g. a
// recipient over the limit: a client is expected to send it again later.
type uncountedError struct{ *deltasmtp.StatusError }

func (e uncountedError) Unwrap() error { return e.StatusError }

type state int32

const (
	stateInit                    state = 0
	stateUpgrade                 state = 1
	stateEnforceAuthentication   state = 2
	stateEnforceSecureConnection state = 3
	stateGreeted                 state = 4
	stateMail                    state = 5
)

// Conn is a connection inside a smtp server.
type Conn struct {
	ctx context.Context

	conn     net.Conn
	receiver *smtpreader.Receiver
	sender   *smtpwriter.Sender

	deadline deadline.Renewer // command deadline of conn

	state state

	server *Server

	session Session
	client  clientState  // what the client negotiated
	tx      Envelope     // current mail transaction, From and MailOptions set by MAIL
	rcpts   [4]Recipient // initial backing array of tx.Rcpts, saves an allocation

	transactions int  // MAIL commands in this session (RFC 9422 MAILMAX)
	errors       int  // rejected commands since the last accepted recipient or message
	bdatRejected bool // the last command was a rejected BDAT, see reject

	data     messageReader // reads the message of DATA or BDAT
	bdatLine string        // the last BDAT command line, see commandLine
}

// clientState holds what the server knows about the client. It is discarded
// after STARTTLS (RFC 3207 section 4.2).
type clientState struct {
	esmtp      bool     // EHLO was used instead of HELO
	helo       string   // domain given in HELO / EHLO
	mechanisms []string // auth mechanisms offered in EHLO
	didAuth    bool     // client is authenticated
}

// resetTx ends the mail transaction (MAIL, RSET, after a message). The
// recipients keep their backing array, a session reuses it.
func (c *Conn) resetTx() {
	clear(c.tx.Rcpts) // don't keep the old recipients alive
	c.tx = Envelope{Rcpts: c.tx.Rcpts[:0]}
}

// run loops until an error occurs (quit for example). A handler writes a
// positive reply itself, a returned rejection (a negative *deltasmtp.StatusError)
// is written as reply and the session goes on, any other error ends it.
func (c *Conn) run() error {
	// e.g. after the implicit TLS handshake its deadline is still set
	c.renewDeadline()
	c.writeStatus(c.server.greeting)

	for {
		c.renewDeadline()
		cmd, arg, err := c.nextCommand()
		if err == nil {
			err = c.handle(cmd, arg)
		}
		afterRejectedBdat := c.bdatRejected && cmd == "BDAT"
		c.bdatRejected = false
		if err != nil {
			if err = c.reject(cmd, err, afterRejectedBdat); err != nil {
				return err
			}
		}
	}
}

// reject replies to the command cmd that failed with err if err is a
// rejection (the session goes on) and counts it for WithMaxErrors. It returns
// err if it isn't a rejection, or why the session ends after the reply.
func (c *Conn) reject(cmd string, err error, afterRejectedBdat bool) error {
	smtpErr, ok := rejection(err)
	if !ok {
		return err
	}
	_ = c.reply(smtpErr.Status())
	if smtpErr.Code == 421 {
		// RFC 5321 section 3.8: the server closes the connection after 421.
		return errClosing
	}
	c.bdatRejected = cmd == "BDAT"

	// Not counted: recipients over the limit (the client sends them later), and
	// the BDAT chunks a client pipelined after a rejected one (RFC 3030: the
	// server accepts and discards them).
	if _, uncounted := err.(uncountedError); uncounted || afterRejectedBdat { //nolint:errorlint // returned unwrapped
		return nil
	}
	c.errors++
	if c.server.maxErrors > 0 && c.errors >= c.server.maxErrors {
		return errTooManyErrors
	}
	return nil
}

// nextCommand reads the next line and parses it.
// The command is always returned upper case. A line that isn't a command is
// rejected with ErrBadSyntax, the session goes on.
func (c *Conn) nextCommand() (cmd string, arg string, err error) {
	b, err := c.receiver.ReadFullLineBytes()
	if err != nil {
		return "", "", err
	}
	line := c.commandLine(b)
	cmd, arg, err = parse.Cmd(line)
	if logger := c.logger(); logger.Enabled(c.ctx, slog.LevelDebug) {
		if cmd == "AUTH" {
			// The initial response contains the credentials.
			mech, _, _ := strings.Cut(arg, " ")
			line = "AUTH " + mech + " ..."
		}
		logger.LogAttrs(c.ctx, slog.LevelDebug, "read", slog.String("line", line))
	}
	if err != nil {
		return "", "", deltasmtp.ErrBadSyntax
	}
	return cmd, arg, nil
}

// commandLine returns the command line b as a string. A string is only
// allocated for a line it hasn't returned just before: the commands without
// arguments are constants, and the BDAT line of every full chunk of a message
// is the same (comparing string(b) doesn't allocate). Other lines aren't kept,
// e.g. an AUTH line with credentials.
func (c *Conn) commandLine(b []byte) string {
	switch string(b) {
	case "DATA":
		return "DATA"
	case "RSET":
		return "RSET"
	case "NOOP":
		return "NOOP"
	case "QUIT":
		return "QUIT"
	case c.bdatLine:
		return c.bdatLine
	}

	line := string(b)
	if len(line) > 5 && strings.EqualFold(line[:5], "BDAT ") {
		c.bdatLine = line
	}
	return line
}

// Commands are dispatched to the appropriate handler functions.
func (c *Conn) handle(cmd string, arg string) error {
	// allowed in every state
	switch cmd {
	case "":
		return deltasmtp.ErrBadSyntax
	case "HELO", "EHLO":
		return c.handleGreet(cmd == "EHLO", arg)
	case "NOOP":
		return c.reply(deltasmtp.Noop)
	case "VRFY":
		return c.handleVrfy(arg)
	case "QUIT":
		if arg != "" {
			return deltasmtp.ErrNoParameters
		}
		return errQuit
	case "RSET", "STARTTLS":
		// No parameters allowed (RFC 5321 section 4.1.1.5, RFC 3207 section 4),
		// checked before the state: a syntax error is rejected as such.
		if arg != "" {
			return deltasmtp.ErrNoParameters
		}
	default: // depends on the state
	}

	switch c.state {
	case stateInit, stateUpgrade:
		if cmd == "RSET" {
			return c.handleRSET()
		}
		return commandUnknown(cmd)
	case stateEnforceSecureConnection:
		if cmd == "RSET" {
			return deltasmtp.ErrSecureConnectionRequired
		}
		return c.handleBeforeMail(cmd, arg, deltasmtp.ErrSecureConnectionRequired)
	case stateEnforceAuthentication:
		if cmd == "AUTH" {
			// After EHLO there is a mechanism (an enforce authentication precondition),
			// after HELO none is offered: the client has to send EHLO.
			if !c.client.esmtp {
				return deltasmtp.ErrAuthRequiresEHLO
			}
			return c.handleAuth(arg)
		}
		return c.handleBeforeMail(cmd, arg, deltasmtp.ErrAuthRequired)
	case stateGreeted:
		switch cmd {
		case "MAIL":
			return c.handleMail(arg)
		case "AUTH":
			if len(c.client.mechanisms) > 0 {
				return c.handleAuth(arg)
			}
			return deltasmtp.ErrAuthUnsupported
		}
		return c.handleBeforeMail(cmd, arg, nil)
	case stateMail:
		switch cmd {
		case "RCPT":
			return c.handleRcpt(arg)
		case "RSET":
			return c.handleRSET()
		case "BDAT":
			if !c.server.enableCHUNKING {
				return c.handleBdatDiscard(arg)
			}
			return c.handleBdat(arg)
		case "DATA":
			return c.handleData(arg)
		case "STARTTLS":
			return c.handleStartTLS()
		default:
			return commandUnknown(cmd)
		}
	default:
		return fmt.Errorf("unsupported state %d, how?", c.state)
	}
}

// handleBeforeMail handles the commands of the states after the greeting
// without a transaction. Any other command is rejected with unknown, nil
// rejects it as unknown command.
func (c *Conn) handleBeforeMail(cmd string, arg string, unknown *deltasmtp.StatusError) error {
	switch cmd {
	case "RSET":
		return c.handleRSET()
	case "STARTTLS":
		return c.handleStartTLS()
	// RFC 5321, always consume bdat data if capabilities were sent
	case "BDAT":
		return c.handleBdatDiscard(arg)
	}
	if unknown == nil {
		return commandUnknown(cmd)
	}
	return unknown
}

// commandUnknown rejects cmd in the current state: a known command with
// ErrBadSequence (e.g. MAIL before EHLO or during a transaction), any other one
// as not implemented.
func commandUnknown(cmd string) error {
	switch cmd {
	case "MAIL", "RCPT", "DATA", "BDAT", "RSET", "AUTH", "STARTTLS":
		return deltasmtp.ErrBadSequence
	}
	return deltasmtp.NewStatus(502, deltasmtp.EnhancedCode{5, 5, 1}, cmd+" command unknown").Err()
}

// Server returns the server this connection comes from.
func (c *Conn) Server() *Server {
	return c.server
}

// close closes the connection and the session, err is the reason, nil for a regular end (e.g. QUIT).
func (c *Conn) close(err error) {
	c.logger().DebugContext(c.ctx, "connection is closing")

	// flush any pending data from writer before closing connection, the
	// writer is gone if the connection was closed before
	if c.sender != nil {
		_ = c.sender.Flush()
	}

	closeErr := c.conn.Close()
	if closeErr != nil {
		if err == nil {
			err = closeErr
		} else {
			err = errors.Join(err, closeErr)
		}
	}

	if err != nil {
		c.logger().ErrorContext(c.ctx, "close error", slog.Any("err", err))
	}

	// Cleared first: if Close panics, the recover of handleConn calls close
	// again, Close must not run (and panic) a second time.
	if session := c.session; session != nil {
		c.session = nil
		session.Close(c.ctx, err)
	}
}

// TLSConnectionState returns the connection's TLS connection state.
// Zero values are returned if the connection doesn't use TLS.
func (c *Conn) TLSConnectionState() (tls.ConnectionState, bool) {
	tc, ok := c.conn.(*tls.Conn)
	if !ok {
		return tls.ConnectionState{}, ok
	}
	return tc.ConnectionState(), true
}

// isTLS reports whether the connection is encrypted by TLS.
func (c *Conn) isTLS() bool {
	_, ok := c.conn.(*tls.Conn)
	return ok
}

// Hostname returns the name of the connected client.
func (c *Conn) Hostname() string {
	return c.client.helo
}

// ESMTP reports whether ESMTP was used (EHLO instead of HELO).
func (c *Conn) ESMTP() bool {
	return c.client.esmtp
}

// Authenticated reports whether the client succeeded with AUTH. The identity
// is known to the sasl.Server returned by AuthSession.Auth (e.g. its
// authenticator callback), the server doesn't get it. False again after
// STARTTLS, the client has to authenticate again (RFC 3207 section 4.2).
func (c *Conn) Authenticated() bool {
	return c.client.didAuth
}

// Conn returns the connection.
func (c *Conn) Conn() net.Conn {
	return c.conn
}

func (c *Conn) handleRSET() error {
	err := c.reset()
	if err != nil {
		return err
	}
	return c.reply(deltasmtp.Reset)
}

// handleError handles error and closes the connection afterwards.
func (c *Conn) handleError(err error) {
	// e.g. after a timeout the deadline is over, the reply needs a new one
	c.renewDeadline()

	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed) {
		c.close(fmt.Errorf("connection closed unexpectedly: %w", err))
		return
	}

	if neterr, ok := errors.AsType[net.Error](err); ok && neterr.Timeout() {
		c.writeStatus(deltasmtp.ErrIdleTimeout.Status())
		c.close(fmt.Errorf("idle timeout: %w", err))
		return
	}

	if errors.Is(err, errClosing) {
		c.close(nil)
		return
	}

	if errors.Is(err, errQuit) {
		c.writeStatus(deltasmtp.Quit)
		c.close(nil)
		return
	}

	if errors.Is(err, errTooManyTransactions) {
		c.writeStatus(deltasmtp.ErrTooManyTransactions.Status())
		c.close(err)
		return
	}

	if errors.Is(err, errTooManyErrors) {
		c.writeStatus(deltasmtp.ErrTooManyErrors.Status())
		c.close(err)
		return
	}

	if errors.Is(err, errMessageTooLarge) {
		c.writeStatus(deltasmtp.ErrDataTooLarge.Status())
		c.close(err)
		return
	}

	if errors.Is(err, deltasmtp.ErrTooLongLine) {
		c.writeStatus(deltasmtp.ErrCommandLineTooLong.Status())
		c.close(errors.New("line too long"))
		return
	}

	c.writeStatus(deltasmtp.ErrConnection.Status())
	c.close(fmt.Errorf("unknown error: %w", err))
}

func (c *Conn) logger() *slog.Logger {
	// The session is nil if it couldn't be created or is already closed.
	if s, ok := c.session.(LoggerSession); ok {
		if logger := s.Logger(c.ctx); logger != nil {
			return logger
		}
	}
	return c.server.logger
}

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

// renewDeadline renews the deadline to at least now plus the command timeout,
// a zero timeout means no deadline. It is called before a command line is read
// and covers the reply to the command as well.
func (c *Conn) renewDeadline() {
	c.deadline.Set(c.conn, c.server.commandTimeout)
}

// setDataDeadline sets the read and write deadline for a whole DATA or BDAT
// transfer to now plus the data timeout, a zero data timeout means no deadline.
func (c *Conn) setDataDeadline() {
	deadline.Set(c.conn, c.server.dataTimeout)
	c.deadline.Reset()
}

// reset ends the mail transaction and resets the session (Session.Reset).
func (c *Conn) reset() error {
	if c.state == stateMail {
		c.state = stateGreeted
	}

	c.resetTx()

	ctx, err := c.session.Reset(c.ctx, c.state == stateUpgrade)
	// A session returning an error usually returns a nil context with it, which must not
	// replace the one used by Close and the logging.
	if ctx != nil {
		c.ctx = ctx
	}
	return err
}
