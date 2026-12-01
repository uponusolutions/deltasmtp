// Package mailer implements a mailer to send mail by deltasmtp.
// It uses the client library and provides high level functionality.
package mailer

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"

	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/deltasmtp/client"
)

// Mailer implements a smtp client sending mail to a server. It holds one
// connection and is not safe for concurrent use, use a Mailer per goroutine.
type Mailer struct {
	client *client.Client
	cfg    additionalConfig

	// verifying is set while a Verifier holds the connection.
	verifying bool
	// dialed is set if the connection was dialed for the current send or
	// verification, reset by ready when it reuses one. A failed MAIL on a reused
	// connection asks for a new one (see mailError), also if it carried no MAIL
	// yet (e.g. after Connect or VRFY). It shares the word of verifying.
	dialed bool
	// transactions counts the MAIL commands sent on the connection (RFC 9422 MAILMAX),
	// up to math.MaxInt32. An int32 shares the word of verifying, Mailer keeps its
	// size class.
	transactions int32
	// learnedRcpts is the recipient limit learned from a rejection for too many
	// recipients, 0 if none. It lowers RCPTMAX and WithMaxRecipients: the server
	// allows fewer, e.g. Postfix without RCPTMAX or a policy limit.
	learnedRcpts int
}

// New returns a new mailer.
// You need to set at least the server address to get a working mailer.
//
// By default STARTTLS is enforced (SecurityStartTLS) and the server
// certificate is verified, so nothing is sent unencrypted. Use WithSecurity
// to choose a different mode.
func New(opts ...Option) *Mailer {
	return NewFromConfig(NewConfig(opts...))
}

// NewFromConfig returns a new mailer from an existing config.
func NewFromConfig(cfg Config) *Mailer {
	return &Mailer{
		cfg:    cfg.extra,
		client: client.NewFromConfig(cfg.client),
	}
}

// Client returns the inner smtp client. Use with caution.
func (c *Mailer) Client() *client.Client {
	return c.client
}

// Connect connects to one of the server addresses, secured as configured (see
// WithSecurity) and authenticated if a SASL client is set and the server supports AUTH.
// On an error the connection is closed. It fails with ErrVerifying while a Verifier of
// c is active, a new connection would lose its transaction.
func (c *Mailer) Connect(ctx context.Context) error {
	if c.verifying {
		return ErrVerifying
	}
	return c.connect(ctx)
}

var (
	// ErrNoServerAddress is returned without a server address (see
	// WithServerAddresses). It is a configuration error, permanent (see
	// deltasmtp.Failure.Permanent).
	ErrNoServerAddress error = permanentError("smtp: no server address")
	// ErrUnknownSecurity is returned if WithSecurity got a value that isn't one of
	// the Security constants: nothing is sent rather than falling back to an
	// unencrypted connection. It is a configuration error, permanent.
	ErrUnknownSecurity error = permanentError("smtp: unknown security")
	// ErrNoSTARTTLS is returned with SecurityStartTLS if the server doesn't offer
	// STARTTLS. It is temporary like a failed TLS handshake: the server may offer
	// it again later (Postfix also defers the mail if TLS is required).
	ErrNoSTARTTLS = errors.New("smtp: server doesn't support STARTTLS")
	// ErrNoRecipients is returned by Send and Mailer.SendAdvanced without
	// recipients, nothing is sent.
	ErrNoRecipients = errors.New("smtp: no recipients")
)

// permanentError is an error retrying can't fix, see deltasmtp.Failure.Permanent.
type permanentError string

func (e permanentError) Error() string { return string(e) }

// Permanent marks the error as permanent.
func (permanentError) Permanent() bool { return true }

// connect connects to the first server address that works. If none does, it
// returns the error of the first one that failed temporarily, the last error only
// if all failed permanently: a backup server rejecting the client (e.g. 554 to
// the greeting) mustn't bounce a mail the primary may take later.
func (c *Mailer) connect(ctx context.Context) error {
	if c.cfg.security < SecurityStartTLS || c.cfg.security > SecurityTLS {
		return ErrUnknownSecurity
	}
	err := ErrNoServerAddress
	var temporary error
	for _, addrs := range c.cfg.serverAddresses {
		for p := range addrs {
			i := (p + c.cfg.serverAddressIndex) % len(addrs)
			if i < 0 { // a negative index counts from the end
				i += len(addrs)
			}
			if err = c.connectAddress(ctx, addrs[i]); err == nil {
				return nil
			}
			if temporary == nil && (deltasmtp.Failure{Error: err}).Temporary() {
				temporary = err
			}
		}
	}
	if temporary != nil {
		return temporary
	}
	return err
}

func (c *Mailer) connectAddress(ctx context.Context, addr string) error {
	c.transactions = 0
	c.dialed = true
	sec := c.cfg.security
	var err error
	if sec == SecurityTLS {
		err = c.client.DialTLS(ctx, c.cfg.tlsConfig, addr)
	} else {
		err = c.client.Dial(ctx, addr)
	}
	if err != nil {
		return err // closed by Dial
	}

	// Dial covers the setup up to EHLO with ctx, watch the rest of it as well.
	var fallback error // why SecurityPreferStartTLS goes on without TLS
	if sec == SecurityStartTLS || sec == SecurityPreferStartTLS {
		err = c.watch(ctx, func() error { return c.startTLS(addr) })
		if err != nil && sec == SecurityPreferStartTLS {
			fallback, err = err, nil
			if !errors.Is(fallback, ErrNoSTARTTLS) {
				err = c.client.Dial(ctx, addr) // the connection is closed, fall back to plain
			}
		}
	}
	if err == nil {
		err = c.watch(ctx, c.auth)
	}
	if err != nil {
		// A connection without the configured security and auth mustn't be reused.
		_ = c.client.Close()
		return err
	}
	if c.cfg.observer != nil {
		(*c.cfg.observer).Connected(ctx, c, fallback)
	}
	return nil
}

// startTLS starts TLS if the server offers it, otherwise it returns
// ErrNoSTARTTLS (SecurityStartTLS disconnects then).
func (c *Mailer) startTLS(addr string) error {
	if _, ok := c.client.Extension("STARTTLS"); !ok {
		if c.cfg.security == SecurityStartTLS {
			_ = c.Disconnect()
		}
		return ErrNoSTARTTLS
	}
	serverName, _, _ := net.SplitHostPort(addr)
	return c.client.StartTLS(c.cfg.tlsConfig, serverName)
}

// auth authenticates with the SASL client if there is one and the server
// offers AUTH.
func (c *Mailer) auth() error {
	if _, ok := c.client.Extension("AUTH"); !ok || c.cfg.saslClient == nil {
		return nil
	}
	if err := c.client.Auth(c.cfg.saslClient); err != nil {
		_ = c.Disconnect()
		return err
	}
	return nil
}

// reset sends RSET.
func (c *Mailer) reset() error {
	return c.cmd(c.client.Reset(), c.client.ResetResponse)
}

// cmd returns the error of sending a command, or with pipelining its response.
func (c *Mailer) cmd(err error, response func() error) error {
	if err != nil || !c.client.PipeliningActive() {
		return err
	}
	return response()
}

// unwatch ends client.CloseOnDone with stop and returns err of the watched
// commands, wrapped in ctx.Err() if ctx is done: the connection may have been
// closed by it, the commands fail with I/O errors then.
func (c *Mailer) unwatch(ctx context.Context, stop func() bool, err error) error {
	if !stop() {
		_ = c.client.Close()
	}
	if ctxErr := ctx.Err(); ctxErr != nil && err != nil && !errors.Is(err, ctxErr) {
		return fmt.Errorf("%w: %w", ctxErr, err)
	}
	return err
}

// Disconnect ends current connection gracefully, if any exists.
func (c *Mailer) Disconnect() error {
	return c.cmd(c.client.Quit(), c.client.QuitResponse)
}

// Terminate ends current connection forcefully.
func (c *Mailer) Terminate() error {
	return c.client.Close()
}

// Connected reports whether c has a connection.
func (c *Mailer) Connected() bool {
	return c.client.Connected()
}

// ServerAddress returns the current server address.
func (c *Mailer) ServerAddress() string {
	return c.client.ServerAddress()
}

// ServerName returns the current server name.
func (c *Mailer) ServerName() string {
	return c.client.ServerName()
}

// mail sends MAIL, counted against the transaction limit, see mailError for the errors.
// wait reads a pipelined response as well, otherwise it has to be passed to mailError.
func (c *Mailer) mail(from string, opts *deltasmtp.MailOptions, wait bool) error {
	if c.transactions < math.MaxInt32 {
		c.transactions++
	}
	err := c.client.Mail(from, opts)
	if wait {
		err = c.cmd(err, c.client.MailResponse)
	}
	return c.mailError(err)
}

// errRenew asks to send a MAIL again on a new connection, see mailError.
var errRenew = errors.New("smtp: the connection can't take another transaction")

// mailError returns err of MAIL, or errRenew after earlier transactions on the
// connection or on a reused one (nothing of this one was sent yet) if
//   - the server replied 421 (the client closed the connection): it may limit the
//     transactions without MAILMAX (e.g. Exim). The limit isn't learned, the 421
//     may have another reason.
//   - the connection failed (not a reply nor a refusal of the client): the server
//     dropped the idle connection without a 421, e.g. after its timeout or a restart.
func (c *Mailer) mailError(err error) error {
	// A connection dialed for this MAIL isn't renewed: a server answering 421
	// to every first MAIL would loop.
	if err == nil || c.dialed && c.transactions <= 1 {
		return err
	}
	if code := deltasmtp.StatusCode(err); code == 421 || code == 0 && !errors.Is(err, client.ErrRefused) {
		_ = c.client.Close() // a failed connection may still look connected
		return errRenew
	}
	return err
}

// ready connects if needed, or again once the connection has used up its transactions.
func (c *Mailer) ready(ctx context.Context) error {
	if c.client.Connected() && !c.exhausted() {
		c.dialed = false
		return nil
	}
	_ = c.watch(ctx, c.Disconnect) // no-op without a connection, closes it also on failure
	return c.connect(ctx)
}

// watch runs the commands of f with the connection bound to ctx: once ctx is
// done the connection is closed, see client.CloseOnDone and unwatch.
func (c *Mailer) watch(ctx context.Context, f func() error) error {
	stop := c.client.CloseOnDone(ctx)
	return c.unwatch(ctx, stop, f())
}

// exhausted reports whether the connection reached RFC 9422 MAILMAX or WithMaxTransactions.
func (c *Mailer) exhausted() bool {
	n, ok := c.client.MaxTransactions()
	if !ok {
		n = int(c.cfg.maxTransactions)
	}
	return n > 0 && int(c.transactions) >= n
}

// maxRecipients returns RFC 9422 RCPTMAX or WithMaxRecipients, lowered to the
// learned limit, 0 is unlimited.
func (c *Mailer) maxRecipients() int {
	n, ok := c.client.MaxRecipients()
	if !ok {
		n = c.cfg.maxRecipients
	}
	if c.learnedRcpts > 0 && (n <= 0 || c.learnedRcpts < n) {
		return c.learnedRcpts
	}
	return n
}

// supportsUTF8 reports whether the server supports SMTPUTF8.
func (c *Mailer) supportsUTF8() bool {
	_, ok := c.client.Extension("SMTPUTF8")
	return ok
}
