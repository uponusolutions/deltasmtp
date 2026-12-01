package server

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strings"

	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/deltasmtp/internal/deadline"
	"github.com/uponusolutions/deltasmtp/internal/parse"
	"github.com/uponusolutions/deltasmtp/internal/smtpreader"
	"github.com/uponusolutions/deltasmtp/internal/smtpwriter"
)

// closeError ends the session after the client exceeded a limit: reply is
// sent, then the connection is closed.
type closeError struct {
	msg   string
	reply *deltasmtp.StatusError
}

func (e *closeError) Error() string { return e.msg }

// Is makes a closeError match ErrLimitExceeded.
func (*closeError) Is(target error) bool { return target == ErrLimitExceeded }

var (
	// errMessageTooLarge is returned by the DATA and BDAT handlers if the message
	// exceeded the maximum message size. The payload remaining on the wire was not
	// consumed, so the connection is out of sync and must be closed.
	errMessageTooLarge = &closeError{"smtp: maximum message size exceeded", deltasmtp.ErrDataTooLarge}
	// errTooManyTransactions is returned by the MAIL handler if the client exceeded
	// the transactions per session, it can only continue in a new session.
	errTooManyTransactions = &closeError{"smtp: maximum transactions exceeded", deltasmtp.ErrTooManyTransactions}
	// errTooManyErrors is returned by run if the client exceeded the rejected
	// commands per session.
	errTooManyErrors = &closeError{"smtp: maximum errors exceeded", deltasmtp.ErrTooManyErrors}
)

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
	// The context returned by Observer.ConnStart, nil if the connection isn't
	// observed (anymore), see close.
	observed context.Context

	conn     net.Conn
	receiver *smtpreader.Receiver
	sender   *smtpwriter.Sender

	deadline deadline.Renewer // command deadline of conn

	state        state
	bdatRejected bool // the last command was a rejected BDAT, see reject; next to state, it takes its padding
	panicked     bool // the session panicked, see recoverPanic; in the padding of state as well
	// Rejected BDATs not counted for WithMaxErrors since the last counted one, see reject.
	uncountedBdats uint8

	server *Server

	session Session
	client  clientState  // what the client negotiated
	tx      Envelope     // current mail transaction, From and MailOptions set by MAIL
	rcpts   [4]Recipient // initial backing array of tx.Rcpts, saves an allocation

	transactions int // MAIL commands in this session (RFC 9422 MAILMAX)
	errors       int // rejected commands since the last accepted recipient or message
	authErrors   int // rejected AUTH commands in this session, never reset (see WithMaxErrors)

	data     messageReader // reads the message of DATA or BDAT
	bdatLine string        // the last BDAT command line, see commandLine

	// Measures the transfer of a message, nil until the first observed message.
	timer *messageTimer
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
// is written as reply and the session goes on, any other error ends it. cmd is
// the command that ended the session, "" if none was read.
func (c *Conn) run() (cmd string, err error) {
	// e.g. after the implicit TLS handshake its deadline is still set
	c.renewDeadline()
	c.writeStatus(c.server.greeting)

	for {
		c.renewDeadline()
		var arg string
		cmd, arg, err = c.nextCommand()
		if err == nil {
			err = c.handle(cmd, arg)
		}
		afterRejectedBdat := c.bdatRejected && cmd == "BDAT"
		c.bdatRejected = false
		if err != nil {
			if err = c.reject(cmd, err, afterRejectedBdat); err != nil {
				return cmd, err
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
	if o := c.server.observer; o != nil {
		o.Rejected(c.ctx, c, cmd, smtpErr)
	}
	if smtpErr.Code == 421 {
		// RFC 5321 section 3.8: the server closes the connection after 421.
		return errClosing
	}
	// RFC 3030: the server accepts and discards the BDAT chunks a client
	// pipelined after a rejected one, they aren't counted. The pipeline ends
	// with the LAST chunk and at most maxUncountedBdats chunks are uncounted,
	// so a client can't send rejected chunks endlessly.
	if afterRejectedBdat {
		c.uncountedBdats++
	} else {
		c.uncountedBdats = 0
	}
	c.bdatRejected = cmd == "BDAT" && !c.lastBdat() && c.uncountedBdats < maxUncountedBdats

	// Not counted: recipients over the limit (the client sends them later), and
	// the pipelined BDAT chunks.
	if _, uncounted := err.(uncountedError); uncounted || afterRejectedBdat { //nolint:errorlint // returned unwrapped
		return nil
	}
	c.errors++
	if cmd == "AUTH" {
		c.authErrors++
	}
	if c.server.maxErrors > 0 && (c.errors >= c.server.maxErrors || c.authErrors >= c.server.maxErrors) {
		return errTooManyErrors
	}
	return nil
}

// maxUncountedBdats is the number of BDAT chunks pipelined after a rejected one
// that aren't counted for WithMaxErrors, a client pipelines a few at most.
const maxUncountedBdats = 32

// lastBdat reports whether the last BDAT command line had LAST, or was malformed.
func (c *Conn) lastBdat() bool {
	if len(c.bdatLine) <= len("BDAT ") { // e.g. "BDAT" without a chunk
		return true
	}
	_, last, err := smtpreader.BdatArg(c.bdatLine[len("BDAT "):])
	return last || err != nil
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
	// A bare "BDAT" too: lastBdat must not look at an older BDAT line then.
	if len(line) >= 4 && strings.EqualFold(line[:4], "BDAT") && (len(line) == 4 || line[4] == ' ') {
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
			return c.handleBdat(arg)
		case "DATA":
			return c.handleData(arg)
		case "STARTTLS":
			// Not during a transaction (like Postfix): its envelope was negotiated
			// in plain text, the client has to end it with RSET first.
			return deltasmtp.ErrBadSequence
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
		return c.handleBdat(arg)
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

func (c *Conn) logger() *slog.Logger {
	// The session is nil if it couldn't be created or is already closed. After
	// a panic it isn't asked: Logger may be what panicked.
	if s, ok := c.session.(LoggerSession); ok && !c.panicked {
		if logger := s.Logger(c.ctx); logger != nil {
			return logger
		}
	}
	return c.server.logger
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

	upgrade := c.state == stateUpgrade
	ctx, err := c.session.Reset(c.ctx, upgrade)
	// A session returning an error usually returns a nil context with it, which must not
	// replace the one used by Close and the logging.
	if ctx != nil {
		c.ctx = ctx
	}
	if upgrade && err == nil {
		// Reported once per upgrade: a RSET before the EHLO after STARTTLS
		// reports it, the EHLO doesn't reset again.
		c.state = stateInit
	}
	return err
}
