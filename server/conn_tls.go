package server

import (
	"crypto/tls"

	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/deltasmtp/internal/deadline"
)

// handleStartTLS upgrades the connection to TLS (RFC 3207).
func (c *Conn) handleStartTLS() error {
	if _, isTLS := c.TLSConnectionState(); isTLS {
		return deltasmtp.ErrAlreadyTLS
	}

	if c.server.tlsConfig == nil {
		return deltasmtp.ErrTLSNotSupported
	}

	// allow the session to change tlsConfig
	tlsConfig := c.server.tlsConfig
	if s, ok := c.session.(STARTTLSSession); ok {
		var err error
		if tlsConfig, err = s.STARTTLS(c.ctx, tlsConfig); err != nil {
			return c.newStatusError(deltasmtp.ErrTLSConfig, err)
		}
		if tlsConfig == nil {
			return deltasmtp.ErrTLSConfigNil
		}
	}

	c.writeStatus(deltasmtp.StartTLS)
	// Commands pipelined after STARTTLS were sent in plain text, they are discarded
	// by resetting the receiver below (RFC 3207 section 5). The reply is flushed
	// even then, writeStatus would hold it back for them.
	if err := c.sender.Flush(); err != nil {
		return err
	}

	// Upgrade to TLS
	tlsConn := tls.Server(c.conn, tlsConfig)

	if err := c.handshake(tlsConn); err != nil {
		// err is not a smtp error and will terminate the connection
		return err
	}

	// Under the lock: Server.Close reads it from another goroutine.
	c.server.locker.Lock()
	c.conn = tlsConn
	c.server.locker.Unlock()
	c.receiver.Reset(tlsConn)
	c.sender.Reset(tlsConn)
	// RFC 3207 section 4.2: the server MUST discard any knowledge obtained
	// from the client, such as the argument to the EHLO command, which was
	// not obtained from the TLS negotiation itself. This also revokes the
	// authentication.
	c.client = clientState{}
	c.state = stateUpgrade // like stateInit, but EHLO resets the session

	return nil
}

// handshake runs the TLS handshake within the TLS handshake timeout,
// the next renewal sets the command deadline again.
func (c *Conn) handshake(tlsConn *tls.Conn) error {
	deadline.Set(tlsConn, c.server.tlsHandshakeTimeout)
	c.deadline.Reset()
	if err := tlsConn.HandshakeContext(c.ctx); err != nil {
		return handshakeError{err}
	}
	return nil
}

// handshakeError is a failed TLS handshake, it matches ErrTLSHandshake. It
// ends the session without a reply (the client couldn't read it) and is logged
// at Info: mostly clients cause it, e.g. scanners or outdated TLS versions.
type handshakeError struct{ err error }

func (e handshakeError) Error() string { return ErrTLSHandshake.Error() + ": " + e.err.Error() }

func (e handshakeError) Unwrap() error { return e.err }

func (handshakeError) Is(target error) bool { return target == ErrTLSHandshake }
