package server_test

import (
	"context"
	"io"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/uponusolutions/deltasmtp/server"
)

type baseOnlySession struct{ server.BaseSession }

func (baseOnlySession) Data(_ context.Context, r func() io.Reader) (string, error) {
	_, err := io.Copy(io.Discard, r())
	return "", err
}

// A session embedding BaseSession only has to implement Data.
var _ server.Session = baseOnlySession{}

func TestBaseSessionDefaults(t *testing.T) {
	var s server.BaseSession
	ctx := context.Background()

	got, err := s.Reset(ctx, false)
	require.NoError(t, err)
	require.Equal(t, ctx, got)
	require.NoError(t, s.Mail(ctx, "a@b", nil))
	require.NoError(t, s.Rcpt(ctx, "a@b", nil))
	st, err := s.Verify(ctx, "a@b", nil)
	require.NoError(t, err)
	require.Nil(t, st)
	require.Nil(t, s.Logger(ctx))
	require.Empty(t, s.AuthMechanisms(ctx))
	_, err = s.Auth(ctx, "PLAIN")
	require.Error(t, err)
	cfg, err := s.STARTTLS(ctx, nil)
	require.NoError(t, err)
	require.Nil(t, cfg)
}
