package server

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"runtime/debug"

	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/deltasmtp/internal/smtpreader"
	"github.com/uponusolutions/deltasmtp/internal/smtpwriter"
)

func (s *Server) handleConn(ctx context.Context, conn net.Conn) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	c := &Conn{
		ctx:      ctx,
		server:   s,
		conn:     conn,
		sender:   s.newSender(conn),
		receiver: s.newReceiver(conn),
	}
	c.tx.Rcpts = c.rcpts[:0]
	c.renewDeadline() // for the greeting

	var ip string
	if s.maxConnectionsPerIP > 0 {
		ip = remoteIP(conn)
	}
	refusal, refused := s.register(c, ip)
	defer s.unregister(c, ip) // after the recover below
	defer c.recoverPanic()

	if refused != nil {
		if refusal != nil {
			c.writeStatus(refusal)
		}
		c.close(nil, slog.LevelInfo)
		if o := s.observer; o != nil {
			o.ConnRefused(c.ctx, c, refused)
		}
		return
	}
	if o := s.observer; o != nil {
		c.ctx = o.ConnStart(c.ctx, c)
		c.observed = c.ctx
	}
	c.serve()
}

// register adds c to the connections of the server. It is refused (refused is
// the reason) if the server is closing (ErrServerClosed: accepted before Close,
// registered after it closed the connections; no reply) or a connection limit
// is exceeded (ErrConnectionLimit, ErrConnectionLimitPerIP; refusal is the
// reply). ip counts the connections per IP, "" doesn't.
func (s *Server) register(c *Conn, ip string) (refusal *deltasmtp.Status, refused error) {
	s.locker.Lock()
	defer s.locker.Unlock()

	s.conns[c] = struct{}{}
	if ip != "" {
		s.connsByIP[ip]++
	}

	switch {
	case s.closing:
		return nil, ErrServerClosed
	case s.maxConnections > 0 && len(s.conns) > s.maxConnections:
		// Overall limit first, the client isn't at fault for a busy server.
		return deltasmtp.ErrTooManyConnections.Status(), ErrConnectionLimit
	case ip != "" && s.connsByIP[ip] > s.maxConnectionsPerIP:
		// Same reply as Postfix for smtpd_client_connection_count_limit.
		return deltasmtp.NewStatus(421, deltasmtp.EnhancedCode{4, 7, 0},
			fmt.Sprintf("%s Error: too many connections from %s", s.hostname, ip)), ErrConnectionLimitPerIP
	}
	return nil, nil
}

// unregister removes c, registered with ip, from the connections of the server
// and releases its buffers.
func (s *Server) unregister(c *Conn, ip string) {
	s.locker.Lock()
	delete(s.conns, c)
	if ip != "" {
		if s.connsByIP[ip]--; s.connsByIP[ip] <= 0 {
			delete(s.connsByIP, ip)
		}
	}
	s.locker.Unlock()

	s.releaseBuffers(c)
	s.wg.Done()
}

// recoverPanic recovers a panic of the session (e.g. of the backend), replies
// 421 and closes the connection, the server goes on.
func (c *Conn) recoverPanic() {
	err := recover() //nolint:revive // recoverPanic is the deferred function itself (defer c.recoverPanic())
	if err == nil {
		return
	}
	if !c.panicked {
		c.panicked = true // the logger of the session isn't used anymore
		// A panic below, e.g. of Session.Close, is recovered by a second call:
		// it only logs and closes, close calls neither Close nor ConnEnd twice.
		defer c.recoverPanic()
		c.writeStatus(deltasmtp.ErrInternal.Status())
		if o := c.server.observer; o != nil {
			o.Rejected(c.ctx, c, "", deltasmtp.ErrInternal)
		}
	}
	c.logger().ErrorContext(c.ctx, "panic serving",
		slog.Any("err", err), slog.String("stack", string(debug.Stack())))
	c.close(ErrPanic, slog.LevelError)
}

// serve creates the session and runs it until the connection ends.
func (c *Conn) serve() {
	// Implicit TLS: the handshake comes first, so NewSession sees the TLS state
	// (e.g. the client certificate). A failed handshake creates no session.
	if tlsConn, ok := c.conn.(*tls.Conn); ok {
		if err := c.handshake(tlsConn); err != nil {
			c.handleError("", err)
			return
		}
	}

	ctx, session, err := c.server.backend.NewSession(c.ctx, c)
	if err != nil {
		// Instead of the greeting, e.g. 554 for a blocked client (RFC 5321 section 3.1).
		status := deltasmtp.ErrConnection
		if smtpErr, ok := rejection(err); ok {
			status = smtpErr
		}
		c.writeStatus(status.Status())
		if o := c.server.observer; o != nil {
			o.Rejected(c.ctx, c, "", status)
		}
		c.close(fmt.Errorf("couldn't create session: %w", err), slog.LevelError)
		return
	}
	c.ctx = ctx
	c.session = session
	c.logger().DebugContext(c.ctx, "connection is opened")

	// run always returns an error when finished, e.g. errQuit
	c.handleError(c.run()) // with the command that ended the session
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

// close closes the connection and the session, err is the reason, nil for a
// regular end (e.g. QUIT), logged at level. Failing to close the connection is
// logged as error.
func (c *Conn) close(err error, level slog.Level) {
	c.logger().DebugContext(c.ctx, "connection is closing")

	// flush any pending data from writer before closing connection, the
	// writer is gone if the connection was closed before
	if c.sender != nil {
		_ = c.sender.Flush()
	}

	// Already closed e.g. by Server.Close or after a failed write, not a failure.
	if closeErr := c.conn.Close(); closeErr != nil && !errors.Is(closeErr, net.ErrClosed) {
		level = slog.LevelError
		if err == nil {
			err = closeErr
		} else {
			err = errors.Join(err, closeErr)
		}
	}

	if err != nil {
		c.logger().Log(c.ctx, level, "connection closed", slog.Any("err", err))
	}

	// Cleared first: if Close panics, the recover of handleConn calls close
	// again, Close must not run (and panic) a second time.
	if session := c.session; session != nil {
		c.session = nil
		session.Close(c.ctx, err)
	}

	// Like the session, ended once even if ConnEnd panics.
	if ctx := c.observed; ctx != nil {
		c.observed = nil
		c.server.observer.ConnEnd(ctx, c, err)
	}
}

// handleError sends the last reply for err, after the command cmd ("" for none),
// and closes the connection.
func (c *Conn) handleError(cmd string, err error) {
	// e.g. after a timeout the deadline is over, the reply needs a new one
	c.renewDeadline()

	reply, level, reason := closeReply(err)
	if reply != nil {
		c.writeStatus(reply)
		if o := c.server.observer; o != nil && reply.Code >= 400 {
			o.Rejected(c.ctx, c, cmd, (*deltasmtp.StatusError)(reply))
		}
	}
	c.close(reason, level)
}

// closeReply returns the last reply before the connection is closed after err,
// nil for none, and the reason the session ends (see Session.Close) with its
// log level. The client's doing (it disconnected, timed out or exceeded a
// limit) isn't an error of the server, it is logged at slog.LevelInfo.
func closeReply(err error) (*deltasmtp.Status, slog.Level, error) {
	if errors.Is(err, ErrTLSHandshake) { // before the timeout: a reply would be plain text
		return nil, slog.LevelInfo, err
	}
	if limit, ok := errors.AsType[*closeError](err); ok {
		return limit.reply.Status(), slog.LevelInfo, err
	}
	if outOfSync, ok := errors.AsType[smtpreader.OutOfSyncError](err); ok {
		return outOfSync.Status(), slog.LevelInfo, err
	}
	if neterr, ok := errors.AsType[net.Error](err); ok && neterr.Timeout() {
		return deltasmtp.ErrIdleTimeout.Status(), slog.LevelInfo, fmt.Errorf("idle timeout: %w", err)
	}
	switch {
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, net.ErrClosed):
		return nil, slog.LevelInfo, fmt.Errorf("connection closed unexpectedly: %w", err)
	case errors.Is(err, errClosing):
		return nil, slog.LevelInfo, nil
	case errors.Is(err, errQuit):
		return deltasmtp.Quit, slog.LevelInfo, nil
	case errors.Is(err, deltasmtp.ErrTooLongLine):
		return deltasmtp.ErrCommandLineTooLong.Status(), slog.LevelInfo, errors.New("line too long")
	default:
		return deltasmtp.ErrConnection.Status(), slog.LevelError, fmt.Errorf("unknown error: %w", err)
	}
}
