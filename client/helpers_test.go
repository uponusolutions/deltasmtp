package client

import (
	"bytes"
	"strings"

	"github.com/uponusolutions/deltasmtp/tester"
)

// crlf replaces the line endings of s with CRLF.
func crlf(s string) string { return strings.ReplaceAll(s, "\n", "\r\n") }

// fakeClient returns a client on a fake connection that reads server and the
// buffer the client writes to.
func fakeClient(server string, opts ...Option) (*Client, *bytes.Buffer) {
	wrote := &bytes.Buffer{}
	c := New(opts...)
	c.setConn(tester.NewFakeConn(server, wrote))
	return c, wrote
}
