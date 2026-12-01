package mailer

import (
	"context"
	"errors"
	"io"

	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/deltasmtp/resolve"
)

// Report contains responses and failures after sending a mail.
type Report struct {
	Responses []Response
	Failures  deltasmtp.Failures
}

// Err returns the failures joined as one error naming the recipients, nil if
// every recipient was accepted.
func (r Report) Err() error {
	return r.Failures.Err()
}

// Response contains the response of a smtp server for specific recipients.
// Rcpts may share the backing array of the recipients passed to send.
type Response struct {
	Status *deltasmtp.Status
	Rcpts  []string
}

// Message is an RFC 822-style mail: headers, a blank line and the body, with CRLF
// terminated lines. Bcc recipients are recipients that aren't in the headers.
// Sent with DATA, a stray CR or LF (not part of a CRLF) is replaced with a space
// like Postfix does, it could smuggle commands (see client.Data): a message
// with "\n" line ends arrives as a single line, convert them to "\r\n" first.
//
// It is read once per transaction (see Mailer.SendAdvanced):
//
//   - string or []byte: isn't modified or retained. The size is announced with
//     SIZE and BDAT sends it as a single chunk, if the server supports them.
//   - func() io.Reader or func() (io.ReadCloser, error): called once per
//     transaction, it has to return the whole message every time, e.g. by
//     opening a file. The reader is closed after the transaction if it is an
//     io.Closer. An error fails the remaining recipients. A reader with a
//     Len() int method (e.g. *bytes.Reader, see package multireader) is
//     announced with SIZE.
//
// Only these exact types are accepted, convert named types at the call site.
type Message interface {
	string | []byte | func() io.Reader | func() (io.ReadCloser, error)
}

// Send sends msg from from to rcpts, see SendAdvanced.
func (c *Mailer) Send[M Message](ctx context.Context, from string, rcpts []string, msg M) (Report, error) {
	return c.SendAdvanced(ctx, from, deltasmtp.MailOptions{}, rcpts, nil, msg)
}

// SendAdvanced sends msg from from to rcpts, rcptsOptions[i] applies to rcpts[i].
// rcptsOptions may be shorter than rcpts (the missing ones are nil), a longer
// one is an error. It fails with ErrVerifying while a Verifier of c is active.
//
// It uses the connection of c or opens one, also once the connection reached RFC 9422
// MAILMAX (otherwise WithMaxTransactions) or the server rejects MAIL with 421 after
// earlier transactions. mailOptions.Size defaults to the size of msg, SMTPUTF8 is used
// if the server supports it, also for an ASCII message (a design decision: raw UTF-8
// in a header needs it too).
//
// A transaction has at most RFC 9422 RCPTMAX (otherwise WithMaxRecipients) accepted
// recipients, further transactions take the remaining ones. A recipient rejected for
// too many recipients (452, RFC 5321 section 4.5.3.1.10, or 552 with X.5.3) ends the
// transaction, it and the remaining ones go to the next, with at most as many as were
// accepted. This learned limit is kept for the following transactions of c.
//
// The Report has a response per transaction and the rejected recipients. On an error
// the remaining recipients fail with it and no further transaction is started. Once
// ctx is done no transaction is started and the connection of a running one, or one
// being set up (greeting, EHLO, STARTTLS, AUTH), is closed, the error matches ctx.Err().
func (c *Mailer) SendAdvanced[M Message](
	ctx context.Context,
	from string,
	mailOptions deltasmtp.MailOptions,
	rcpts []string,
	rcptsOptions []*deltasmtp.RcptOptions,
	msg M,
) (Report, error) {
	if c.cfg.observer == nil {
		return c.sendAdvanced(ctx, from, mailOptions, rcpts, rcptsOptions, msg)
	}
	o := *c.cfg.observer
	ctx = o.SendStart(ctx, c, from, rcpts)
	res, err := c.sendAdvanced(ctx, from, mailOptions, rcpts, rcptsOptions, msg)
	o.SendEnd(ctx, c, res, err)
	return res, err
}

// sendAdvanced is SendAdvanced without the observer.
func (c *Mailer) sendAdvanced[M Message](
	ctx context.Context,
	from string,
	mailOptions deltasmtp.MailOptions,
	rcpts []string,
	rcptsOptions []*deltasmtp.RcptOptions,
	msg M,
) (res Report, err error) {
	if len(rcpts) < 1 {
		return res, ErrNoRecipients
	}
	if len(rcptsOptions) > len(rcpts) {
		// Parallel slices, a longer one is a mistake of the caller: the
		// options would apply to the wrong recipients.
		return res, errors.New("more recipient options than recipients")
	}
	if c.verifying {
		return res.fail(rcpts, nil, ErrVerifying)
	}

	for len(rcpts) > 0 {
		if err := ctx.Err(); err != nil {
			return res.fail(rcpts, nil, err)
		}
		if err := c.ready(ctx); err != nil {
			return res.fail(rcpts, nil, err)
		}

		body, err := open(msg)
		if err != nil {
			return res.fail(rcpts, nil, err)
		}
		t := transaction{c: c, rcpts: rcpts, timed: c.cfg.observer != nil}
		stop := c.client.CloseOnDone(ctx)
		status, err := t.send(from, mailOptions, rcptsOptions, body)
		err = c.unwatch(ctx, stop, err)
		if tr := t.transfer; tr.done {
			(*c.cfg.observer).Transferred(ctx, c, tr.size, tr.transfer, tr.reply, tr.err)
		}
		res.Failures = append(res.Failures, t.failures...)

		switch {
		case errors.Is(err, errRenew):
			continue
		case err != nil:
			return res.fail(rcpts, t.failures, err)
		case status == nil: // every recipient was rejected
		default:
			res.Responses = append(res.Responses, Response{Status: status, Rcpts: t.accepted})
		}
		rcpts, rcptsOptions = t.remaining(rcpts, rcptsOptions)
	}

	return res, nil
}

// remaining returns the deferred recipients and the ones of all that weren't sent,
// with their options.
func (t *transaction) remaining(all []string, opts []*deltasmtp.RcptOptions) ([]string, []*deltasmtp.RcptOptions) {
	n := len(t.rcpts)
	if len(t.deferred) == 0 {
		return all[n:], opts[min(n, len(opts)):]
	}
	rcpts := make([]string, 0, len(t.deferred)+len(all)-n)
	rcptsOpts := make([]*deltasmtp.RcptOptions, 0, cap(rcpts))
	for _, i := range t.deferred {
		rcpts, rcptsOpts = append(rcpts, all[i]), append(rcptsOpts, rcptOption(opts, i))
	}
	// opts may be shorter than all, the missing options are nil either way.
	return append(rcpts, all[n:]...), append(rcptsOpts, opts[min(n, len(opts)):]...)
}

// fail adds rcpts, without the ones in failures, as failure with err.
func (r Report) fail(rcpts []string, failures deltasmtp.Failures, err error) (Report, error) {
	if rcpts = acceptedRcpts(rcpts, failures); len(rcpts) > 0 {
		r.Failures = append(r.Failures, deltasmtp.Failure{Rcpts: rcpts, Error: err})
	}
	return r, err
}

// Send sends the mail msg from from to rcpts.
//
// The recipients are grouped by their MX servers, or sent to the servers of
// WithServerAddresses, and every server gets its own connection, see
// Mailer.SendAdvanced for the transactions on it and Message for msg.
//
// Recipients that couldn't be resolved, were rejected or whose server failed are
// in Report.Failures. err is only set if an MX lookup failed temporarily (e.g. the
// DNS server didn't respond): the recipients of that domain are temporary failures,
// the others are sent nevertheless. Without recipients err is ErrNoRecipients.
//
// The default SecurityStartTLS also applies to MX delivery, pass
// WithSecurity(SecurityPreferStartTLS) for opportunistic TLS as usual between
// mail servers.
func Send[M Message](ctx context.Context, from string, rcpts []string, msg M, opts ...Option) (res Report, err error) {
	if len(rcpts) == 0 {
		return res, ErrNoRecipients
	}
	unresolved, err := perServer(ctx, rcpts, opts, func(m *Mailer, rcpts []string) {
		r, _ := m.Send(ctx, from, rcpts, msg) // the error is in r.Failures
		res.Responses = append(res.Responses, r.Responses...)
		res.Failures = append(res.Failures, r.Failures...)
	})
	res.Failures = append(unresolved, res.Failures...)
	return res, err
}

// perServer calls f with a new Mailer for every server of rcpts, the configured server
// addresses or the MX servers, and disconnects it. It returns the unresolved recipients.
func perServer(ctx context.Context, rcpts []string, opts []Option, f func(m *Mailer, rcpts []string)) (deltasmtp.Failures, error) {
	config := NewConfig(opts...)
	mx := resolve.Result{Servers: []resolve.Server{{Rcpts: rcpts, Addresses: config.extra.serverAddresses}}}
	var err error
	if len(config.extra.serverAddresses) == 0 {
		// A failed lookup only fails the recipients of its domain, the others are sent.
		mx, err = resolve.New(config.extra.dns).Recipients(ctx, rcpts)
	}

	for _, server := range mx.Servers {
		config.extra.serverAddresses = server.Addresses
		m := NewFromConfig(config)
		f(m, server.Rcpts)
		_ = m.watch(ctx, m.Disconnect) // ends an open transaction as well
	}
	return mx.Failures, err
}

// acceptedRcpts returns rcpts without the ones in failures, rcpts isn't modified.
func acceptedRcpts(rcpts []string, failures deltasmtp.Failures) []string {
	if len(failures) == 0 {
		return rcpts
	}

	failed := make(map[string]struct{}, len(failures))
	for _, fail := range failures {
		for _, rcpt := range fail.Rcpts {
			failed[rcpt] = struct{}{}
		}
	}

	accepted := make([]string, 0, max(len(rcpts)-len(failed), 0))
	for _, rcpt := range rcpts {
		if _, ok := failed[rcpt]; !ok {
			accepted = append(accepted, rcpt)
		}
	}
	return accepted
}
