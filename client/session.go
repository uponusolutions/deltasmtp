package client

import (
	"crypto/tls"
	"net"
	"strconv"
	"strings"
	"time"
)

// session is the state of the current or, after disconnect, the last connection.
//
// Only conn is reset on disconnect, the rest is kept to be able to use
// ServerAddress(), ServerName() and Extension() after disconnect. The whole
// session is reset when dialing, so it never describes a server of a previous
// connection.
type session struct {
	// keep a reference to the connection so it can be used to create a TLS
	// connection later, nil if disconnected
	conn       net.Conn
	address    string            // Format address:port, set on dial.
	name       string            // server greet name, set when the server greets the client
	ext        map[string]string // supported extensions of the server after ehlo
	pipelining pipeliningState   // reset when ext is set
	// connected is when the connection was set up (see sinceStart), only with
	// an observer: Close reports the connection to Observer.Closed if it isn't
	// 0, and resets it.
	connected time.Duration
}

// TLSConnectionState returns the TLS connection state, ok is false if the
// connection isn't encrypted (neither DialTLS nor StartTLS succeeded) or closed.
func (c *Client) TLSConnectionState() (tls.ConnectionState, bool) {
	tc, ok := c.session.conn.(*tls.Conn)
	if !ok {
		return tls.ConnectionState{}, false
	}
	return tc.ConnectionState(), true
}

// Extension reports whether an extension is supported by the server.
// The extension name is case-insensitive. If the extension is supported,
// Extension also returns a string that contains any parameters the
// server specifies for the extension.
func (c *Client) Extension(ext string) (param string, ok bool) {
	param, ok = c.session.ext[strings.ToUpper(ext)]
	return param, ok
}

// hasExt reports whether the server supports the extension name, given in
// upper case.
func (c *Client) hasExt(name string) bool {
	_, ok := c.session.ext[name]
	return ok
}

// SupportsAuth checks whether an authentication mechanism is supported.
func (c *Client) SupportsAuth(mech string) bool {
	mechs, ok := c.session.ext["AUTH"]
	if !ok {
		return false
	}
	for m := range strings.SplitSeq(mechs, " ") {
		if strings.EqualFold(m, mech) {
			return true
		}
	}
	return false
}

// MaxMessageSize returns the maximum message size accepted by the server.
// 0 means unlimited.
//
// If the server doesn't convey this information, ok = false is returned.
func (c *Client) MaxMessageSize() (size int64, ok bool) {
	v := c.session.ext["SIZE"]
	if v == "" {
		return 0, false
	}
	size, err := strconv.ParseInt(v, 10, 64)
	if err != nil || size < 0 {
		return 0, false
	}
	return size, true
}

// MaxTransactions returns the maximum number of transactions (MAIL commands)
// the server accepts in a session, as advertised by LIMITS MAILMAX (RFC 9422).
//
// If the server doesn't convey this information, ok = false is returned.
func (c *Client) MaxTransactions() (n int, ok bool) {
	return limit(c.session.ext, "MAILMAX")
}

// MaxRecipients returns the maximum number of RCPT commands the server accepts
// in a transaction, as advertised by LIMITS RCPTMAX (RFC 9422).
//
// If the server doesn't convey this information, ok = false is returned.
func (c *Client) MaxRecipients() (n int, ok bool) {
	return limit(c.session.ext, "RCPTMAX")
}

// Connected reports whether the client has a connection.
func (c *Client) Connected() bool {
	return c.session.conn != nil
}

// ServerAddress returns the address of the current or last connection.
func (c *Client) ServerAddress() string {
	return c.session.address
}

// ServerName returns the name the server of the current or last connection
// greeted with.
func (c *Client) ServerName() string {
	return c.session.name
}
