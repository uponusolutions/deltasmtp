package client

import (
	"bytes"
	"encoding/base64"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/uponusolutions/go-sasl"
)

// Don't send a trailing space on AUTH command when there's no initial response:
// https://github.com/golang/go/issues/17794
func TestClientAuthTrimSpace(t *testing.T) {
	c, wrote := fakeClient("334 notbase64\r\n501 5.0.0 Negotiation cancelled")
	require.Error(t, c.Auth(toServerNoRespAuth{}))
	require.NoError(t, c.Close())
	require.Equal(t, "AUTH FOOAUTH\r\n*\r\n", wrote.String())
}

// toServerNoRespAuth is an implementation of Auth that only implements
// the Start method, and returns "FOOAUTH", nil, nil. Notably, it returns
// nil for "toServer" so we can test that we don't send spaces at the end of
// the line. See TestClientAuthTrimSpace.
type toServerNoRespAuth struct{}

func (toServerNoRespAuth) Start() (proto string, toServer []byte, err error) {
	return "FOOAUTH", nil, nil
}

func (toServerNoRespAuth) Next(_ []byte) (toServer []byte, err error) {
	panic("unexpected call")
}

func TestAuthFailed(t *testing.T) {
	c, wrote := fakeClient(crlf(`220 hello world
250-mx.google.com at your service
250 AUTH LOGIN PLAIN
535-Invalid credentials
535 please see www.example.com
221 Goodbye
`))
	defer func() { _ = c.Close() }()

	require.NoError(t, c.greet())
	require.NoError(t, c.Hello())
	require.EqualError(t, c.Auth(sasl.NewPlainClient("", "user", "pass")),
		"535 Invalid credentials\nplease see www.example.com")
	require.NoError(t, c.Quit())

	require.Equal(t, "EHLO localhost\r\nAUTH PLAIN AHVzZXIAcGFzcw==\r\nQUIT\r\n", wrote.String())
}

// A SASL initial response too large to inline within the 512-octet command-line
// limit must be deferred to the first challenge instead of being appended to the
// AUTH command line. https://github.com/emersion/go-smtp/issues/301
func TestClientAuthLargeInitialResponse(t *testing.T) {
	// didHello is set below, so the first server line is the AUTH response.
	c, wrote := fakeClient("334 \r\n235 2.0.0 OK\r\n")

	resp := bytes.Repeat([]byte("x"), 600)
	require.NoError(t, c.Auth(largeInitialRespAuth{mech: "LARGE", resp: resp}))
	_ = c.Close()

	written := wrote.String()
	firstLine, _, _ := strings.Cut(written, "\r\n")
	assert.Equal(t, "AUTH LARGE", firstLine, "the initial response must be deferred")
	assert.LessOrEqual(t, len(firstLine)+2, 512, "AUTH command line exceeds the 512-octet limit")
	// The initial response must still be sent, on its own line.
	assert.Contains(t, written, "\r\n"+base64.StdEncoding.EncodeToString(resp)+"\r\n")
}

// A challenge in the reply to AUTH aborts the exchange instead of dropping the
// deferred initial response.
func TestClientAuthLargeInitialResponseChallenge(t *testing.T) {
	c, wrote := fakeClient("334 Y2hhbGxlbmdl\r\n501 5.7.0 Authentication aborted\r\n")

	require.Error(t, c.Auth(largeInitialRespAuth{mech: "LARGE", resp: bytes.Repeat([]byte("x"), 600)}))
	_ = c.Close()
	require.Equal(t, "AUTH LARGE\r\n*\r\n", wrote.String())
}

// An AUTH line of exactly 512 octets is still sent inline; one more octet defers it.
func TestClientAuthInitialResponseLimit(t *testing.T) {
	resp64 := strings.Repeat("eHh4", 125) // 500 octets
	for _, tc := range []struct {
		mech, server, client string
	}{
		{"ABCD", "235 2.0.0 OK\r\n", "AUTH ABCD " + resp64 + "\r\n"},
		{"ABCDE", "334 \r\n235 2.0.0 OK\r\n", "AUTH ABCDE\r\n" + resp64 + "\r\n"},
	} {
		c, wrote := fakeClient(tc.server)
		require.NoError(t, c.Auth(largeInitialRespAuth{mech: tc.mech, resp: bytes.Repeat([]byte("x"), 375)}), tc.mech)
		_ = c.Close()
		assert.Equal(t, tc.client, wrote.String(), tc.mech)
	}
}

// A mechanism without an initial response must answer the first challenge
// itself, not with an empty line.
func TestClientAuthNoInitialResponse(t *testing.T) {
	c, wrote := fakeClient("334 Y2hhbGxlbmdl\r\n235 2.0.0 OK\r\n")

	require.NoError(t, c.Auth(challengeAuth{}))
	_ = c.Close()
	require.Equal(t, "AUTH CHALLENGE\r\ncmVzcG9uc2U=\r\n", wrote.String())
}

type challengeAuth struct{}

func (challengeAuth) Start() (proto string, toServer []byte, err error) {
	return "CHALLENGE", nil, nil
}

func (challengeAuth) Next(_ []byte) (toServer []byte, err error) {
	return []byte("response"), nil
}

// largeInitialRespAuth returns a large SASL initial response from Start.
type largeInitialRespAuth struct {
	mech string
	resp []byte
}

func (a largeInitialRespAuth) Start() (proto string, toServer []byte, err error) {
	return a.mech, a.resp, nil
}

func (largeInitialRespAuth) Next(_ []byte) (toServer []byte, err error) {
	return nil, nil
}
