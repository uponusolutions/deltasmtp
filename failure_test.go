package deltasmtp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// markedWrapper wraps an error and marks it not permanent.
type markedWrapper struct{ err error }

func (w markedWrapper) Error() string { return w.err.Error() }
func (w markedWrapper) Unwrap() error { return w.err }
func (markedWrapper) Permanent() bool { return false }

type markedError bool

func (markedError) Error() string     { return "marked" }
func (e markedError) Permanent() bool { return bool(e) }

func TestFailureClassification(t *testing.T) {
	for _, tc := range []struct {
		name      string
		err       error
		permanent bool
		temporary bool
	}{
		{name: "None"},
		{name: "5xx", err: NewStatus(550, EnhancedCode{5, 1, 1}, "No such user").Err(), permanent: true},
		{name: "4xx", err: NewStatus(451, EnhancedCode{4, 3, 0}, "Try later").Err(), temporary: true},
		{name: "Wrapped4xx", err: fmt.Errorf("rcpt: %w", ErrRcptNotAccepted), temporary: true}, // 451
		{name: "MarkedPermanent", err: fmt.Errorf("x: %w", markedError(true)), permanent: true},
		{name: "MarkedTemporary", err: markedError(false), temporary: true},
		{name: "Connection", err: io.ErrUnexpectedEOF, temporary: true},
		{name: "Context", err: context.Canceled, temporary: true},
		// The reply decides, even if a permanent error is joined.
		{name: "ReplyFirst", err: errors.Join(ErrConnection, markedError(true)), temporary: true},
		// The outermost classification decides: a wrapper can declare a 5xx not permanent.
		{
			name:      "WrappedNotPermanent",
			err:       markedWrapper{NewStatus(502, EnhancedCode{5, 5, 1}, "VRFY disabled").Err()},
			temporary: true,
		},
		{name: "Wrapped5xx", err: fmt.Errorf("x: %w", NewStatus(550, EnhancedCode{5, 1, 1}, "No").Err()), permanent: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := Failure{Error: tc.err, Rcpts: []string{"a@example.com"}}
			assert.Equal(t, tc.permanent, f.Permanent())
			assert.Equal(t, tc.temporary, f.Temporary())
		})
	}
}

func TestFailuresErr(t *testing.T) {
	require.NoError(t, Failures(nil).Err())
	assert.Equal(t, "error for [a@x.org]", Failures{{Rcpts: []string{"a@x.org"}}}.Err().Error())

	errRejected := NewStatus(550, EnhancedCode{5, 1, 1}, "No such user").Err()
	err := Failures{
		{Error: errRejected, Rcpts: []string{"a@x.org", "b@x.org"}},
		{Error: io.EOF, Rcpts: []string{"c@y.org"}},
	}.Err()
	require.ErrorIs(t, err, errRejected)
	require.ErrorIs(t, err, io.EOF)
	assert.Equal(t, "error for [a@x.org b@x.org]: 550 5.1.1 No such user\nerror for [c@y.org]: EOF", err.Error())
}
