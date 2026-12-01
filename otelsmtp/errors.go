package otelsmtp

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"

	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/deltasmtp/server"
)

// The values of error.type, see ErrorType.
const (
	errorReply    = "smtp_reply"
	errorTimeout  = "timeout"
	errorClosed   = "connection_closed"
	errorCanceled = "canceled"
	errorReset    = "reset"
	errorLimit    = "limit"
	errorPanic    = "panic"
	errorTLS      = "tls"
	errorOther    = "_OTHER"
)

// The indexes of the values of error.type in errorTypes.
const (
	indexNone = iota
	indexReply
	indexReset
	indexLimit
	indexPanic
	indexTLS
	indexTimeout
	indexCanceled
	indexClosed
	indexOther
)

// errorTypes are all values ErrorType returns, by their index.
var errorTypes = [...]string{
	indexNone:     "",
	indexReply:    errorReply,
	indexReset:    errorReset,
	indexLimit:    errorLimit,
	indexPanic:    errorPanic,
	indexTLS:      errorTLS,
	indexTimeout:  errorTimeout,
	indexCanceled: errorCanceled,
	indexClosed:   errorClosed,
	indexOther:    errorOther,
}

// ErrorType returns the value of the attribute error.type for err, "" for nil:
//
//   - "smtp_reply": a rejection (*deltasmtp.StatusError), see attribute smtp.reply.code
//   - "reset": the client ended a BDAT transfer with RSET or QUIT
//   - "limit": the client exceeded a limit of the server, the session ended
//     (server.ErrLimitExceeded, e.g. a message too large)
//   - "panic": the server recovered a panic, e.g. of the backend (server.ErrPanic)
//   - "tls": a TLS handshake failed (server.ErrTLSHandshake), or the client
//     refused the certificate of the server or got a TLS alert
//   - "timeout": a network timeout, e.g. of a read or write deadline, or of
//     connecting (net reports a context ending while it dials as a timeout)
//   - "canceled": the context was canceled or its deadline exceeded
//   - "connection_closed": the connection was closed or ended unexpectedly
//   - "_OTHER": any other error
func ErrorType(err error) string {
	return errorTypes[errorIndex(err)]
}

// errorIndex returns the index of ErrorType(err) in errorTypes.
func errorIndex(err error) int {
	switch {
	case err == nil:
		return indexNone
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return indexCanceled // before timeout: DeadlineExceeded is a net.Error
	case errors.Is(err, deltasmtp.ErrBDATReset), errors.Is(err, deltasmtp.ErrBDATQuit):
		return indexReset
	case errors.Is(err, server.ErrLimitExceeded):
		return indexLimit
	case errors.Is(err, server.ErrPanic):
		return indexPanic
	case deltasmtp.IsStatusError(err):
		return indexReply
	case isTLS(err): // before timeout: a handshake can time out
		return indexTLS
	case isTimeout(err):
		return indexTimeout
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, net.ErrClosed):
		return indexClosed
	default:
		return indexOther
	}
}

// isTimeout reports whether err is a network timeout. errors.AsType instead of
// errors.As: the target of errors.As would be allocated for every error type,
// also nil.
func isTimeout(err error) bool {
	netErr, ok := errors.AsType[net.Error](err)
	return ok && netErr.Timeout()
}

// isTLS reports whether err is a failed TLS handshake.
func isTLS(err error) bool {
	if errors.Is(err, server.ErrTLSHandshake) {
		return true
	}
	if _, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
		return true
	}
	_, ok := errors.AsType[tls.AlertError](err)
	return ok
}
