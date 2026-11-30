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
	"sync"
	"syscall"
	"time"

	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/deltasmtp/internal/smtpreader"
	"github.com/uponusolutions/deltasmtp/internal/smtpwriter"
)

// ErrServerClosed occurs if a server is already closed.
var ErrServerClosed = errors.New("smtp: server already closed")

// Server implements a SMTP server.
type Server struct {
	// The type of network, "tcp" or "unix".
	network string
	// TCP or Unix address to listen on.
	addr string
	// The server TLS configuration.
	tlsConfig *tls.Config

	hostname string

	greeting   *deltasmtp.Status // see New
	extensions extensions        // see New

	maxRecipients int
	// Max transactions (MAIL commands) per session.
	maxTransactions int
	// Max rejected commands per session.
	maxErrors int
	// Max concurrent connections.
	maxConnections int
	// Max concurrent connections per remote IP.
	maxConnectionsPerIP int
	// Max line length for every command except data and bdat.
	maxLineLength int
	// Maximum size when receiving data and bdat.
	maxMessageBytes int64
	// Reader buffer size.
	readerSize int
	// Writer buffer size.
	writerSize int

	commandTimeout      time.Duration
	dataTimeout         time.Duration
	tlsHandshakeTimeout time.Duration

	implicitTLS bool

	// Enforces usage of implicit tls or starttls before accepting commands except
	// EHLO, HELO, NOOP, VRFY, STARTTLS and QUIT.
	enforceSecureConnection bool

	// Enforces usage of authentication.
	enforceAuthentication bool

	// Advertise SMTPUTF8 (RFC 6531) capability.
	// Should be used only if backend supports it.
	enableSMTPUTF8 bool

	// Advertise REQUIRETLS (RFC 8689) capability.
	// Should be used only if backend supports it.
	enableREQUIRETLS bool

	// Advertise CHUNKING (RFC 3030) capability, defaults to true.
	enableCHUNKING bool

	// Advertise BINARYMIME (RFC 3030) capability.
	// Should be used only if backend supports it.
	enableBINARYMIME bool

	// Advertise DSN (RFC 3461) capability.
	// Should be used only if backend supports it.
	enableDSN bool

	// Advertise XOORG capability.
	// Should be used only if backend supports it.
	enableXOORG bool

	// Advertise RRVS (RFC 7293) capability.
	// Should be used only if backend supports it.
	enableRRVS bool

	// Advertise DELIVERBY (RFC 2852) capability.
	// Should be used only if backend supports it.
	enableDELIVERBY bool
	// The minimum time, with seconds precision, that a client
	// may specify in the BY argument with return mode.
	// A zero value indicates no set minimum.
	// Only use if DELIVERBY is enabled.
	// 999999999 is the maximum and 1 the minimum value allowed.
	minimumDeliverInSeconds int

	// Advertise MT-PRIORITY (RFC 6710) capability.
	// Should only be used if backend supports it.
	enableMTPRIORITY bool
	// The priority profile mapping as defined
	// in RFC 6710 section 10.2.
	//
	// PriorityUnspecified advertises no specific profile.
	mtPriorityProfile deltasmtp.PriorityProfile

	// Additional check for every parsed mailbox, nil means no check.
	addressValidator func(addr string) error

	// The server backend.
	backend Backend

	logger *slog.Logger

	wg   sync.WaitGroup
	done chan struct{}

	locker    sync.Mutex
	listeners []net.Listener
	conns     map[*Conn]struct{}
	connsByIP map[string]int
	closing   bool // set by Close, a connection registering afterwards is closed

	// Buffers of closed connections, reused by new ones. All connections of a
	// server have the same buffer sizes.
	senders   sync.Pool // *smtpwriter.Sender
	receivers sync.Pool // *smtpreader.Receiver
}

// Backend returns the backend of the server.
func (s *Server) Backend() Backend {
	return s.backend
}

// New creates a new SMTP server.
//
// The server is bounded by default (line length, message size, recipients,
// concurrent connections (total and per IP) and read/write timeouts). Each limit can be
// disabled explicitly by setting it to zero with the corresponding option.
func New(opts ...Option) *Server {
	s := &Server{
		done:      make(chan struct{}),
		conns:     make(map[*Conn]struct{}),
		connsByIP: make(map[string]int),
		hostname:  "localhost",

		// RFC 4954 extends the maximum line length of the AUTH command (and
		// the SASL responses) to 12288 octets, which also covers commands with
		// all usual ESMTP parameters (RFC 5321 allows 512 octets plus extensions).
		maxLineLength: 12288,

		// 32 MiB
		maxMessageBytes: 32 << 20,

		// RFC 5321 requires at least 100 recipients to be accepted.
		maxRecipients: 1000,

		// Exim's default for smtp_accept_max_per_connection.
		maxTransactions: 1000,

		// Postfix's default for smtpd_hard_error_limit, stops guessing of
		// passwords or recipients while a correct client never gets close.
		maxErrors: 20,

		// Protects against file descriptor and memory exhaustion while being
		// high enough for a busy MTA.
		maxConnections: 1000,

		// Common MTA default (e.g. Postfix smtpd_client_connection_count_limit).
		maxConnectionsPerIP: 10,

		// RFC 6531 allows them, but invisible and direction changing characters
		// make an address look different from what it is.
		addressValidator: UTF8Clean,

		// BDAT (RFC 3030) is passed to Session.Data like DATA, so the backend
		// needs no support for it.
		enableCHUNKING: true,

		// RFC 5321 (Section 4.5.3.2.7) recommends at least 5 minutes.
		commandTimeout: 5 * time.Minute,

		// Whole DATA or BDAT transfer, RFC 5321 (Section 4.5.3.2.6) lets a
		// client wait 10 minutes for the reply after the data, so the transfer
		// itself gets the same. With 32 MiB this requires about 55 KB/s.
		dataTimeout: 10 * time.Minute,

		// Implicit TLS and STARTTLS, very generous like the client.
		tlsHandshakeTimeout: 30 * time.Second,

		// Commands and the message are read through this buffer. DATA is read
		// line by line, with 32 KiB a 13 MB message needs about 400 instead
		// of 3300 reads, about 3 times faster. Larger buffers gain little.
		readerSize: 32 << 10,

		// The server only writes replies, they are small.
		writerSize: 4096,
	}

	for _, o := range opts {
		o(s)
	}

	s.logger = cmp.Or(s.logger, slog.Default())

	// Replies which only depend on the options, built once instead of for
	// every connection.
	s.greeting = deltasmtp.NewStatus(220, deltasmtp.EnhancedCode{}, s.hostname+" ESMTP Service Ready")
	s.extensions = newExtensions(s)

	return s
}

// Serve accepts incoming connections on the Listener l and serves each in its
// own goroutine. It returns nil once the server is closed (Close or Shutdown),
// also if it was closed before, l is closed then. Without a backend (see
// WithBackend) it closes l and returns an error at once.
func (s *Server) Serve(ctx context.Context, l net.Listener) error {
	if s.backend == nil {
		// Every connection would fail with a recovered panic.
		_ = l.Close()
		return errNoBackend
	}

	s.locker.Lock()
	select {
	case <-s.done:
		s.locker.Unlock()
		_ = l.Close()
		return nil
	default:
	}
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
			if retryAccept(err) {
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
		tempDelay = 0

		// Under the lock and only while open: Shutdown waits for the connections
		// once done is closed, an Add after that would race with its Wait.
		s.locker.Lock()
		select {
		case <-s.done:
			s.locker.Unlock()
			_ = c.Close()
			return nil
		default:
		}
		s.wg.Add(1)
		s.locker.Unlock()
		go s.handleConn(ctx, c)
	}
}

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
	admitted, refusal := s.register(c, ip)
	defer s.unregister(c, ip) // after the recover below
	defer c.recoverPanic()

	if !admitted {
		if refusal != nil {
			c.writeStatus(refusal)
		}
		c.close(nil, slog.LevelInfo)
		return
	}
	c.serve()
}

// register adds c to the connections of the server. It isn't admitted if the
// server is closing (accepted before Close, registered after it closed the
// connections; no reply) or a connection limit is exceeded (refusal is the
// reply). ip counts the connections per IP, "" doesn't.
func (s *Server) register(c *Conn, ip string) (admitted bool, refusal *deltasmtp.Status) {
	s.locker.Lock()
	defer s.locker.Unlock()

	s.conns[c] = struct{}{}
	if ip != "" {
		s.connsByIP[ip]++
	}

	switch {
	case s.closing:
		return false, nil
	case s.maxConnections > 0 && len(s.conns) > s.maxConnections:
		// Overall limit first, the client isn't at fault for a busy server.
		return false, deltasmtp.ErrTooManyConnections.Status()
	case ip != "" && s.connsByIP[ip] > s.maxConnectionsPerIP:
		// Same reply as Postfix for smtpd_client_connection_count_limit.
		return false, deltasmtp.NewStatus(421, deltasmtp.EnhancedCode{4, 7, 0},
			fmt.Sprintf("%s Error: too many connections from %s", s.hostname, ip))
	}
	return true, nil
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
	c.writeStatus(deltasmtp.ErrInternal.Status())
	c.logger().ErrorContext(c.ctx, "panic serving",
		slog.Any("err", err), slog.String("stack", string(debug.Stack())))
	c.close(errors.New("recovered from panic inside handleConn"), slog.LevelError)
}

// serve creates the session and runs it until the connection ends.
func (c *Conn) serve() {
	// Implicit TLS: the handshake comes first, so NewSession sees the TLS state
	// (e.g. the client certificate). A failed handshake creates no session.
	if tlsConn, ok := c.conn.(*tls.Conn); ok {
		if err := c.handshake(tlsConn); err != nil {
			c.handleError(err)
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
		c.close(fmt.Errorf("couldn't create session: %w", err), slog.LevelError)
		return
	}
	c.ctx = ctx
	c.session = session
	c.logger().DebugContext(c.ctx, "connection is opened")

	// run always returns an error when finished, e.g. errQuit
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

// Close immediately closes all active listeners and connections, also after
// Shutdown, e.g. when its context expired.
//
// Close returns any error returned from closing the server's underlying
// listener(s), or ErrServerClosed if it was closed before.
func (s *Server) Close() error {
	err := s.closeListeners()

	s.locker.Lock()
	s.closing = true
	conns := make([]net.Conn, 0, len(s.conns))
	for conn := range s.conns {
		conns = append(conns, conn.conn)
	}
	s.locker.Unlock()

	// Closed outside the lock, and the underlying connection of TLS: closing a
	// tls.Conn sends a close_notify alert, which blocks up to 5 seconds if the
	// client stopped reading. A STARTTLS after the copy wraps the closed connection.
	for _, nc := range conns {
		if tc, ok := nc.(*tls.Conn); ok {
			nc = tc.NetConn()
		}
		_ = nc.Close()
	}

	return err
}

// Shutdown gracefully shuts down the server without interrupting any
// active connections. Shutdown works by first closing all open
// listeners and then waiting indefinitely for the connections to end,
// they aren't closed (an idle client stays until the command timeout).
// If the provided context expires before the shutdown is complete,
// Shutdown returns the context's error, otherwise it returns any
// error returned from closing the Server's underlying Listener(s).
// If the server was closed before (Close or Shutdown), it returns
// ErrServerClosed at once without waiting for the connections.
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

// errNoBackend is returned by Serve without WithBackend.
var errNoBackend = errors.New("smtp: no backend, see WithBackend")

// retryAccept reports whether Accept failed temporarily: a timeout, too many
// open files (the limit of the process or the system, freed when connections
// close) or a connection aborted before it was accepted. Like net/http, Serve
// retries then instead of stopping to accept connections.
func retryAccept(err error) bool {
	if ne, ok := errors.AsType[net.Error](err); ok && ne.Timeout() {
		return true
	}
	return errors.Is(err, syscall.EMFILE) || errors.Is(err, syscall.ENFILE) ||
		errors.Is(err, syscall.ECONNABORTED)
}

// closeListeners marks the server as closed and closes its listeners. It
// returns ErrServerClosed if the server was closed before, otherwise the first
// error of closing a listener.
func (s *Server) closeListeners() error {
	// Under the lock: Close and Shutdown may run concurrently, done must be
	// closed only once.
	s.locker.Lock()
	defer s.locker.Unlock()

	select {
	case <-s.done:
		return ErrServerClosed
	default:
		close(s.done)
	}

	var err error
	for _, l := range s.listeners {
		if lerr := l.Close(); lerr != nil && err == nil {
			err = lerr
		}
	}
	return err
}

// Hostname returns the hostname of the server, used in the greeting and the EHLO/HELO reply.
func (s *Server) Hostname() string {
	return s.hostname
}
