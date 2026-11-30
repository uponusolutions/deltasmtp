package deltasmtp

import (
	"errors"
	"fmt"
)

// Failure contains recipients a mail couldn't be delivered to and why, e.g. a
// rejection of the server (*StatusError), a domain without mail server, a broken
// connection or a done context.
type Failure struct {
	Error error
	Rcpts []string
}

// Permanent reports whether retrying the recipients can't succeed. An error
// classifies itself with a Permanent() bool method, the outermost one in the
// chain decides: a *StatusError is permanent for a 5xx reply, others mark
// themselves (e.g. a domain without mail server, a command refused by the
// client, or not permanent: recipients a verifier couldn't check). It is false
// for an error without such a method and without an error.
func (f Failure) Permanent() bool {
	p, ok := errors.AsType[permanent](f.Error)
	return ok && p.Permanent()
}

// permanent is an error that tells whether it is permanent, see Failure.Permanent.
type permanent interface {
	error
	Permanent() bool
}

// Temporary reports whether retrying the recipients later may succeed: every
// failure that isn't permanent, e.g. a 4xx reply, a timeout, a broken connection
// or a done context. It is false without an error.
func (f Failure) Temporary() bool {
	return f.Error != nil && !f.Permanent()
}

// Failures are the failures of a mail, e.g. of a send or verify report.
type Failures []Failure

// Err returns the failures joined as one error naming the recipients, nil if
// there are none.
func (fs Failures) Err() error {
	errs := make([]error, len(fs))
	for i, f := range fs {
		if f.Error == nil {
			errs[i] = fmt.Errorf("error for %s", f.Rcpts) // not a failure, but don't drop the recipients
			continue
		}
		errs[i] = fmt.Errorf("error for %s: %w", f.Rcpts, f.Error)
	}
	return errors.Join(errs...)
}
