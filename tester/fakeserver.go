package tester

import (
	"bufio"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// FakeHandler handles a single command line. Returning false closes the connection.
type FakeHandler func(s *FakeSession, line string) bool

// FakeServer is a scripted SMTP server for client tests. It records every
// received command line (message content excluded) and answers with a default
// reply unless a handler for the verb is set: EHLO/HELO advertise Extensions,
// DATA and BDAT consume the message (chunk), QUIT closes the connection and
// everything else gets 250.
type FakeServer struct {
	Extensions []string               // advertised in the EHLO reply
	Handlers   map[string]FakeHandler // keyed by upper case verb, e.g. "STARTTLS"

	mu       sync.Mutex
	commands []string
}

// FakeSession is a single connection of a FakeServer.
type FakeSession struct {
	conn net.Conn
	r    *bufio.Reader
}

// Reply writes each line terminated by CRLF.
func (s *FakeSession) Reply(lines ...string) {
	for _, l := range lines {
		_, _ = s.conn.Write([]byte(l + "\r\n"))
	}
}

// ReadMessage consumes the message after a 354 reply up to the terminating dot line.
func (s *FakeSession) ReadMessage() error {
	for {
		l, err := s.r.ReadString('\n')
		if err != nil {
			return err
		}
		if l == ".\r\n" {
			return nil
		}
	}
}

// errFakeBdatSize is returned by ReadChunk for a BDAT line without a valid size.
var errFakeBdatSize = errors.New("tester: BDAT without a valid chunk size")

// ReadChunk consumes the chunk of the BDAT command line, e.g. "BDAT 42 LAST".
func (s *FakeSession) ReadChunk(line string) error {
	fields := strings.Fields(line)
	if len(fields) < 2 {
		return errFakeBdatSize
	}
	size, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil || size < 0 {
		return errFakeBdatSize
	}
	_, err = io.CopyN(io.Discard, s.r, size)
	return err
}

// Abort closes the connection with a TCP RST instead of a FIN, like a firewall
// or load balancer dropping it: the next write of the client fails. A handler
// calling it returns false.
func (s *FakeSession) Abort() {
	if tc, ok := s.conn.(*net.TCPConn); ok {
		_ = tc.SetLinger(0) // close sends RST
	}
	_ = s.conn.Close()
}

// StartTLS upgrades the connection to TLS, the handshake runs on the next read.
func (s *FakeSession) StartTLS(cfg *tls.Config) {
	s.conn = tls.Server(s.conn, cfg)
	s.r = bufio.NewReader(s.conn)
}

// Commands returns all received command lines in order, without CRLF.
func (f *FakeServer) Commands() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.commands)
}

// Received reports whether a command with the given verb was received.
func (f *FakeServer) Received(verb string) bool {
	return slices.ContainsFunc(f.Commands(), func(c string) bool { return fakeVerb(c) == verb })
}

func fakeVerb(line string) string {
	verb, _, _ := strings.Cut(strings.ToUpper(line), " ")
	return verb
}

// Listen starts the server on a random local port and returns its address.
// The server is stopped when the test ends.
func (f *FakeServer) Listen(t testing.TB) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })

	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go f.serve(&FakeSession{conn: conn, r: bufio.NewReader(conn)})
		}
	}()
	return l.Addr().String()
}

func (f *FakeServer) serve(s *FakeSession) {
	defer func() { _ = s.conn.Close() }()

	s.Reply("220 fake ESMTP")
	for {
		line, err := s.r.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		verb := fakeVerb(line)

		f.mu.Lock()
		f.commands = append(f.commands, line)
		f.mu.Unlock()

		if h, ok := f.Handlers[verb]; ok {
			if !h(s, line) {
				return
			}
			continue
		}

		switch verb {
		case "EHLO", "HELO":
			reply := []string{"fake"}
			reply = append(reply, f.Extensions...)
			for i, r := range reply {
				sep := "-"
				if i == len(reply)-1 {
					sep = " "
				}
				s.Reply("250" + sep + r)
			}
		case "DATA":
			s.Reply("354 go ahead")
			if s.ReadMessage() != nil {
				return
			}
			s.Reply("250 queued")
		case "BDAT":
			// The chunk isn't a command line: read as commands it would put
			// the session out of sync.
			if s.ReadChunk(line) != nil {
				return
			}
			s.Reply("250 ok")
		case "QUIT":
			s.Reply("221 bye")
			return
		default:
			s.Reply("250 ok")
		}
	}
}
