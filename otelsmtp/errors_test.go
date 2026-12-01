package otelsmtp_test

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/deltasmtp/otelsmtp"
	"github.com/uponusolutions/deltasmtp/server"
)

func TestErrorType(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{nil, ""},
		{errNoMailbox, "smtp_reply"},
		{deltasmtp.ErrBDATReset, "reset"},
		{fmt.Errorf("x: %w", server.ErrLimitExceeded), "limit"},
		{server.ErrPanic, "panic"},
		{fmt.Errorf("x: %w", server.ErrTLSHandshake), "tls"},
		{&tls.CertificateVerificationError{Err: errors.New("x")}, "tls"},
		{fmt.Errorf("remote error: %w", tls.AlertError(40)), "tls"},
		{os.ErrDeadlineExceeded, "timeout"},
		{context.Canceled, "canceled"},
		{context.DeadlineExceeded, "canceled"},
		{io.EOF, "connection_closed"},
		{net.ErrClosed, "connection_closed"},
		{errors.New("x"), "_OTHER"},
	} {
		assert.Equal(t, tc.want, otelsmtp.ErrorType(tc.err), "%v", tc.err)
	}
}
