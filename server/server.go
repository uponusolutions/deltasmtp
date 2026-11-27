// Package server implements the server of the Simple Mail Transfer Protocol as defined in RFC 5321.
//
// It also implements the following extensions:
//
//   - 8BITMIME (RFC 1652)
//   - SIZE (RFC 1870)
//   - ENHANCEDSTATUSCODES (RFC 2034)
//   - DELIVERBY (RFC 2852)
//   - PIPELINING (RFC 2920)
//   - CHUNKING (RFC 3030)
//   - BINARYMIME (RFC 3030)
//   - STARTTLS (RFC 3207)
//   - DSN (RFC 3461, RFC 6533)
//   - AUTH (RFC 4954)
//   - SMTPUTF8 (RFC 6531)
//   - MT-PRIORITY (RFC 6710)
//   - RRVS (RFC 7293)
//   - REQUIRETLS (RFC 8689)
//   - LIMITS (RFC 9422)
//   - XOORG (Exchange Online)
//
// Additional extensions may be handled by other packages.
package server

import (
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"runtime/debug"
	"time"

	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/deltasmtp/internal/smtpreader"
	"github.com/uponusolutions/deltasmtp/internal/smtpwriter"
)

// Serve accepts incoming connections on the Listener l.
func (s *Server) Serve(ctx context.Context, l net.Listener) error {
	s.locker.Lock()
	s.listeners = append(s.listeners, l)
	s.locker.Unlock()

	var tempDelay time.Duration // how long to sleep on accept failure

	for {
		c, err := l.Accept()
		if err != nil {
			select {
			case <-s.done:
				// we called Close()
				return nil
			default:
			}
			if ne, ok := errors.AsType[net.Error](err); ok && ne.Timeout() {
				// Doubles from 5ms up to 1s.
				tempDelay = min(max(2*tempDelay, 5*time.Millisecond), time.Second)
				s.logger.ErrorContext(
					ctx,
					"accept error, retrying",
					slog.Any("err", err),
					slog.Any("temp_delay", tempDelay),
				)
				time.Sleep(tempDelay)
				continue
			}
			return err
		}

		s.wg.Add(1)
		go s.handleConn(ctx, c)
	}
}

func (s *Server) handleConn(ctx context.Context, conn net.Conn) {
	ctx, cancel := context.WithCancel(ctx)

	c := &Conn{
		ctx:      ctx,
		server:   s,
		conn:     conn,
		sender:   s.newSender(conn),
		receiver: s.newReceiver(conn),
	}
	c.renewDeadline() // for the greeting

	var ip string
	if s.maxConnectionsPerIP > 0 {
		ip = remoteIP(conn)
	}
	limited := ip != ""

	s.locker.Lock()
	s.conns[c] = struct{}{}
	if limited {
		s.connsByIP[ip]++
	}
	exceeded := s.maxConnections > 0 && len(s.conns) > s.maxConnections
	exceededPerIP := limited && s.connsByIP[ip] > s.maxConnectionsPerIP
	s.locker.Unlock()

	var err error

	defer func() {
		if err := recover(); err != nil {
			c.writeStatus(deltasmtp.ErrInternal.Status())
			stack := debug.Stack()
			c.logger().ErrorContext(
				c.ctx,
				"panic serving",
				slog.Any("err", err),
				slog.Any("stack", string(stack)),
			)
			c.close(errors.New("recovered from panic inside handleConn"))
		}

		s.locker.Lock()
		delete(s.conns, c)
		if limited {
			if s.connsByIP[ip]--; s.connsByIP[ip] <= 0 {
				delete(s.connsByIP, ip)
			}
		}
		s.locker.Unlock()

		s.releaseBuffers(c)

		s.wg.Done()

		cancel()
	}()

	if exceeded || exceededPerIP {
		// Overall limit first, the client isn't at fault for a busy server.
		status := deltasmtp.ErrTooManyConnections.Status()
		if !exceeded {
			// Same reply as Postfix for smtpd_client_connection_count_limit.
			status = deltasmtp.NewStatus(421, deltasmtp.EnhancedCode{4, 7, 0},
				fmt.Sprintf("%s Error: too many connections from %s", s.hostname, ip))
		}
		c.writeStatus(status)
		c.close(nil)
		return
	}

	sctx, session, err := s.backend.NewSession(ctx, c)
	if err != nil {
		c.close(fmt.Errorf("couldn't create connection wrapper: %w", err))
		return
	}

	// update ctx and set session
	c.ctx = sctx
	c.session = session

	c.logger().DebugContext(c.ctx, "connection is opened")

	// explicit tls handshake call
	if tlsConn, ok := c.conn.(*tls.Conn); ok {
		if err := c.handshake(tlsConn); err != nil {
			c.handleError(err)
			return
		}
	}

	// run always returns an error when finished
	c.handleError(c.run())
}

// newSender returns the writer of a new connection, with the buffer of a
// closed one if possible.
func (s *Server) newSender(conn net.Conn) *smtpwriter.Sender {
	if sender, ok := s.senders.Get().(*smtpwriter.Sender); ok {
		sender.Reset(conn)
		return sender
	}
	return smtpwriter.NewSender(conn, s.writerSize)
}

// newReceiver returns the reader of a new connection, with the buffer of a
// closed one if possible.
func (s *Server) newReceiver(conn net.Conn) *smtpreader.Receiver {
	if receiver, ok := s.receivers.Get().(*smtpreader.Receiver); ok {
		receiver.Reset(conn)
		return receiver
	}
	return smtpreader.NewReceiver(conn, s.readerSize, s.maxLineLength, 0)
}

// releaseBuffers returns the buffers of the closed connection c for reuse.
// The connection can't read or write anymore, Close does nothing more than
// closing it again.
func (s *Server) releaseBuffers(c *Conn) {
	sender, receiver := c.sender, c.receiver
	c.sender, c.receiver = nil, nil

	// Drop the connection, a pooled buffer must not keep it alive.
	sender.Reset(nil)
	receiver.Reset(nil)
	s.senders.Put(sender)
	s.receivers.Put(receiver)
}

// remoteIP returns the remote IP of a TCP connection, or "" for other networks.
func remoteIP(conn net.Conn) string {
	if addr, ok := conn.RemoteAddr().(*net.TCPAddr); ok {
		return addr.IP.String()
	}
	return ""
}

// Listen listens on the address of WithAddr and network of WithNetwork, with TLS
// if WithImplicitTLS is set.
//
// The address defaults to ":smtp", the network to "tcp".
func (s *Server) Listen() (net.Listener, error) {
	network := cmp.Or(s.network, "tcp")
	addr := cmp.Or(s.addr, ":smtp")

	if s.implicitTLS {
		return tls.Listen(network, addr, s.tlsConfig)
	}
	return net.Listen(network, addr)
}

// ListenAndServe listens like Listen and then calls Serve to handle requests
// on incoming connections.
func (s *Server) ListenAndServe(ctx context.Context) error {
	l, err := s.Listen()
	if err != nil {
		return err
	}
	return s.Serve(ctx, l)
}

// Close immediately closes all active listeners and connections.
//
// Close returns any error returned from closing the server's underlying
// listener(s).
func (s *Server) Close() error {
	err := s.closeListeners()
	if errors.Is(err, ErrServerClosed) {
		return err
	}

	s.locker.Lock()
	for conn := range s.conns {
		// directly close underlying connection
		_ = conn.conn.Close()
	}
	s.locker.Unlock()

	return err
}

// Shutdown gracefully shuts down the server without interrupting any
// active connections. Shutdown works by first closing all open
// listeners and then waiting indefinitely for connections to return to
// idle and then shut down.
// If the provided context expires before the shutdown is complete,
// Shutdown returns the context's error, otherwise it returns any
// error returned from closing the Server's underlying Listener(s).
func (s *Server) Shutdown(ctx context.Context) error {
	err := s.closeListeners()
	if errors.Is(err, ErrServerClosed) {
		return err
	}

	connDone := make(chan struct{})
	go func() {
		defer close(connDone)
		s.wg.Wait()
	}()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-connDone:
		return err
	}
}

// closeListeners marks the server as closed and closes its listeners. It
// returns ErrServerClosed if the server was closed before, otherwise the first
// error of closing a listener.
func (s *Server) closeListeners() error {
	select {
	case <-s.done:
		return ErrServerClosed
	default:
		close(s.done)
	}

	var err error
	s.locker.Lock()
	for _, l := range s.listeners {
		if lerr := l.Close(); lerr != nil && err == nil {
			err = lerr
		}
	}
	s.locker.Unlock()
	return err
}

// Hostname returns the configured hostname used in ehlo/helo
func (s *Server) Hostname() string {
	return s.hostname
}
