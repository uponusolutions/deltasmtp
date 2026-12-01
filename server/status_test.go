package server_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/deltasmtp/server"
)

// Verify answers VRFY with a positive status, nil answers 252, a rejection is
// sent and the session goes on.
func TestServer_VerifyReplies(t *testing.T) {
	be, _, c, scanner := testServerAuthenticated(t, nil)

	expect(t, c, scanner, "VRFY <alice@example.org>", "252 2.5.0 ")

	be.verifyStatus = deltasmtp.NewStatus(250, deltasmtp.EnhancedCode{2, 1, 5}, "Alice <alice@example.org>")
	expect(t, c, scanner, "VRFY <alice@example.org>", "250 2.1.5 Alice <alice@example.org>")

	be.verifyStatus = nil
	be.verifyErr = deltasmtp.NewStatus(550, deltasmtp.EnhancedCode{5, 1, 1}, "No such user").Err()
	expect(t, c, scanner, "VRFY <bob@example.org>", "550 5.1.1 No such user")

	expect(t, c, scanner, "NOOP", "250 ")
}

// An unknown VRFY parameter is rejected like one of MAIL or RCPT.
func TestServer_VerifyUnknownParameter(t *testing.T) {
	_, _, c, scanner := testServerAuthenticated(t, nil)

	expect(t, c, scanner, "VRFY <alice@example.org> FOO=BAR", "555 5.5.4 Unknown VRFY argument")
	expect(t, c, scanner, "VRFY <alice@example.org>", "252 ")
}

// A positive status returned as error is no rejection, the connection is closed.
func TestServer_VerifyPositiveErrorCloses(t *testing.T) {
	be, _, c, scanner := testServerAuthenticated(t, nil)

	be.verifyErr = deltasmtp.NewStatus(250, deltasmtp.EnhancedCode{}, "yes").Err()
	expect(t, c, scanner, "VRFY <alice@example.org>", "421 4.4.0 ")
	require.False(t, scanner.Scan(), "connection must be closed")
}

// A positive status returned as error by Mail isn't a success, it is handled
// like any other error.
func TestServer_MailPositiveStatusErrorRejects(t *testing.T) {
	be := &backend{userErr: deltasmtp.NewStatus(250, deltasmtp.EnhancedCode{2, 0, 0}, "Fine").Err()}
	_, _, c, scanner := testServerAuthenticated(t, be)

	expect(t, c, scanner, "MAIL FROM:<root@nsa.gov>", "451 4.0.0 ")
	// no transaction was started
	expect(t, c, scanner, "RCPT TO:<root@gchq.gov.uk>", "503 5.5.1 ")
}

// QUIT instead of the next BDAT chunk ends the session like QUIT does.
func TestServer_Chunking_QuitClosesConnection(t *testing.T) {
	be, _, c, scanner := testServerAuthenticated(t, nil, server.WithEnableCHUNKING(true))
	be.dataErrors = make(chan error, 10)

	expect(t, c, scanner, "MAIL FROM:<root@nsa.gov>", "250 ")
	expect(t, c, scanner, "RCPT TO:<root@gchq.gov.uk>", "250 ")
	_, _ = io.WriteString(c, "BDAT 8\r\nHey <3\r\n")
	requirePrefix(t, readReply(t, c, scanner), "250 ")

	expect(t, c, scanner, "QUIT", "221 ")
	require.ErrorIs(t, <-be.dataErrors, deltasmtp.ErrBDATQuit)
	require.False(t, scanner.Scan(), "connection must be closed after 221")
	require.NoError(t, scanner.Err())
}

// The reader's QUIT ends the session even if the backend replaced the error
// with its own rejection.
func TestServer_Chunking_QuitReplacedByBackend(t *testing.T) {
	be := &backend{replaceDataErr: deltasmtp.NewStatus(554, deltasmtp.EnhancedCode{5, 6, 0}, "Broken").Err()}
	_, _, c, scanner := testServerAuthenticated(t, be, server.WithEnableCHUNKING(true))

	expect(t, c, scanner, "MAIL FROM:<root@nsa.gov>", "250 ")
	expect(t, c, scanner, "RCPT TO:<root@gchq.gov.uk>", "250 ")
	_, _ = io.WriteString(c, "BDAT 3\r\nabc")
	requirePrefix(t, readReply(t, c, scanner), "250 ")

	expect(t, c, scanner, "QUIT", "221 ")
	require.False(t, scanner.Scan(), "connection must be closed after 221")
}

// A backend accepting a message the reader failed on (here a malformed BDAT
// command) doesn't get it accepted, the reader's rejection is the reply.
func TestServer_Chunking_ReaderErrorSwallowed(t *testing.T) {
	_, _, c, scanner := testServerAuthenticated(t, &backend{swallowDataErr: true}, server.WithEnableCHUNKING(true))

	expect(t, c, scanner, "MAIL FROM:<root@nsa.gov>", "250 ")
	expect(t, c, scanner, "RCPT TO:<root@gchq.gov.uk>", "250 ")
	_, _ = io.WriteString(c, "BDAT 3\r\nabc")
	requirePrefix(t, readReply(t, c, scanner), "250 ")

	// The chunk of the malformed BDAT line is skipped, the session goes on.
	_, _ = io.WriteString(c, "BDAT 4 FIRST\r\nNOOP")
	requirePrefix(t, readReply(t, c, scanner), "501 5.5.4 ")
	expect(t, c, scanner, "NOOP", "250 ")
}

// RSET instead of the next chunk resets the session like RSET: a failing
// Session.Reset is the only reply.
func TestServer_Chunking_ResetFails(t *testing.T) {
	be, _, c, scanner := testServerAuthenticated(t, nil, server.WithEnableCHUNKING(true))

	expect(t, c, scanner, "MAIL FROM:<root@nsa.gov>", "250 ")
	expect(t, c, scanner, "RCPT TO:<root@gchq.gov.uk>", "250 ")
	_, _ = io.WriteString(c, "BDAT 3\r\nabc")
	requirePrefix(t, readReply(t, c, scanner), "250 ")

	be.resetErr = deltasmtp.NewStatus(451, deltasmtp.EnhancedCode{4, 3, 0}, "Reset failed").Err()
	expect(t, c, scanner, "RSET", "451 4.3.0 ")
	be.resetErr = nil
	expect(t, c, scanner, "NOOP", "250 ")
}

// A rejected BDAT message counts like any rejection (WithMaxErrors).
func TestServer_Chunking_RejectionCountsForMaxErrors(t *testing.T) {
	be := &backend{dataErr: deltasmtp.NewStatus(554, deltasmtp.EnhancedCode{5, 6, 0}, "Rejected").Err()}
	_, _, c, scanner := testServerAuthenticated(t, be, server.WithEnableCHUNKING(true), server.WithMaxErrors(1))

	expect(t, c, scanner, "MAIL FROM:<root@nsa.gov>", "250 ")
	expect(t, c, scanner, "RCPT TO:<root@gchq.gov.uk>", "250 ")
	_, _ = io.WriteString(c, "BDAT 3 LAST\r\nabc")
	requirePrefix(t, readReply(t, c, scanner), "554 5.6.0 ")
	requirePrefix(t, readReply(t, c, scanner), "421 4.7.0 ")
	require.False(t, scanner.Scan(), "connection must be closed")
}

// A rejection of NewSession is sent instead of the greeting, any other error
// gets 421, then the connection is closed.
func TestServer_NewSessionError(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{
			name: "Rejection",
			err:  deltasmtp.NewStatus(554, deltasmtp.EnhancedCode{5, 7, 1}, "Blocked").Err(),
			want: "554 5.7.1 Blocked",
		},
		{name: "OtherError", err: errors.New("database down"), want: "421 4.4.0 "},
		{
			name: "PositiveStatusError",
			err:  deltasmtp.NewStatus(220, deltasmtp.EnhancedCode{}, "hi").Err(),
			want: "421 4.4.0 ",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			be := server.BackendFunc(func(ctx context.Context, _ *server.Conn) (context.Context, server.Session, error) {
				return ctx, nil, tc.err
			})
			_, _, _, scanner := testServer(t, nil, server.WithBackend(be))

			require.True(t, scanner.Scan())
			requirePrefix(t, scanner.Text(), tc.want)
			require.False(t, scanner.Scan(), "connection must be closed")
		})
	}
}

// A client that doesn't know the recipient limit pipelines more recipients: the
// 452 replies over the limit aren't counted for WithMaxErrors, the message with
// the accepted recipients goes through.
func TestServer_RecipientLimitNotCountedAsError(t *testing.T) {
	_, _, c, scanner := testServerAuthenticated(t, nil, server.WithMaxRecipients(5), server.WithMaxErrors(3))

	var b strings.Builder
	b.WriteString("MAIL FROM:<root@nsa.gov>\r\n")
	for i := range 30 {
		fmt.Fprintf(&b, "RCPT TO:<r%d@gchq.gov.uk>\r\n", i)
	}
	b.WriteString("DATA\r\n")
	_, _ = io.WriteString(c, b.String())

	requirePrefix(t, readReply(t, c, scanner), "250 ") // MAIL
	for range 5 {
		requirePrefix(t, readReply(t, c, scanner), "250 ")
	}
	for range 25 {
		requirePrefix(t, readReply(t, c, scanner), "452 4.5.3 ")
	}
	requirePrefix(t, readReply(t, c, scanner), "354 ")
	_, _ = io.WriteString(c, "Subject: a\r\n\r\nbody\r\n.\r\n")
	requirePrefix(t, readReply(t, c, scanner), "250 ")
}

// RFC 3030: BDAT chunks pipelined after a rejected one are discarded without
// counting for WithMaxErrors, the session goes on.
func TestServer_Chunking_PipelinedAfterRejectionNotCounted(t *testing.T) {
	be := &backend{rejectAfterOpen: deltasmtp.NewStatus(554, deltasmtp.EnhancedCode{5, 7, 1}, "Spam").Err()}
	_, _, c, scanner := testServerAuthenticated(t, be, server.WithEnableCHUNKING(true), server.WithMaxErrors(3))

	expect(t, c, scanner, "MAIL FROM:<root@nsa.gov>", "250 ")
	expect(t, c, scanner, "RCPT TO:<root@gchq.gov.uk>", "250 ")
	_, _ = io.WriteString(c, "BDAT 3\r\nabc"+strings.Repeat("BDAT 3\r\nabc", 10)+"BDAT 3 LAST\r\nabc")

	requirePrefix(t, readReply(t, c, scanner), "554 5.7.1 ")
	for range 11 {
		requirePrefix(t, readReply(t, c, scanner), "503 ")
	}
	expect(t, c, scanner, "NOOP", "250 ")

	// A BDAT after another command is a normal error again.
	_, _ = io.WriteString(c, "BDAT 3\r\nabc")
	requirePrefix(t, readReply(t, c, scanner), "503 ")
	expect(t, c, scanner, "NOOP", "250 ")
}

// Session.Data accepting a DATA message without reading it gets 451, not 250:
// without the 354 the client never sent it. The transaction stays open.
func TestServer_DataAcceptedUnread(t *testing.T) {
	be, _, c, scanner := testServerAuthenticated(t, &backend{acceptUnread: true})

	expect(t, c, scanner, "MAIL FROM:<root@nsa.gov>", "250 ")
	expect(t, c, scanner, "RCPT TO:<root@gchq.gov.uk>", "250 ")
	expect(t, c, scanner, "DATA", "451 4.3.0 ")

	be.acceptUnread = false
	expect(t, c, scanner, "DATA", "354 ")
	expect(t, c, scanner, "Hey\r\n.", "250 ")
}

// A panicking Session.Close is recovered like any panic of a session, the
// server goes on (it used to run Close again and crash the process).
func TestServer_SessionClosePanics(t *testing.T) {
	be := &backend{panicOnClose: true}
	_, _, c, scanner := testServerAuthenticated(t, be, server.WithLogger(slog.New(slog.DiscardHandler)))
	expect(t, c, scanner, "QUIT", "221 ")
	require.False(t, scanner.Scan())

	// the server still serves new connections
	c2, err := net.Dial("tcp", c.RemoteAddr().String())
	require.NoError(t, err)
	defer func() { _ = c2.Close() }()
	scanner2 := bufio.NewScanner(c2)
	require.True(t, scanner2.Scan())
	requirePrefix(t, scanner2.Text(), "220 ")
}

// RFC 5321 section 3.8: a 421 from the backend closes the connection after
// the reply.
func TestServer_Rejection421Closes(t *testing.T) {
	be := &backend{}
	_, _, c, scanner := testServerAuthenticated(t, be)
	be.userErr = deltasmtp.NewStatus(421, deltasmtp.EnhancedCode{4, 3, 0}, "Shutting down").Err()
	expect(t, c, scanner, "MAIL FROM:<root@nsa.gov>", "421 4.3.0 ")
	require.False(t, scanner.Scan(), "connection must be closed after 421")
}

// A read error in the middle of a message (here the data timeout) leaves the
// rest of it on the wire: the connection is closed, the rest must never be
// read as commands (SMTP smuggling), whatever the backend returned.
func TestServer_ReadErrorDuringMessageCloses(t *testing.T) {
	rejected := deltasmtp.NewStatus(451, deltasmtp.EnhancedCode{4, 3, 0}, "read failed").Err()
	for _, tc := range []struct {
		name  string
		be    *backend
		start string
	}{
		{name: "DATA rejected", be: &backend{replaceDataErr: rejected}, start: "DATA\r\n"},
		{name: "DATA swallowed", be: &backend{swallowDataErr: true}, start: "DATA\r\n"},
		{name: "BDAT rejected", be: &backend{replaceDataErr: rejected}, start: "BDAT 100 LAST\r\n"},
		{name: "BDAT swallowed", be: &backend{swallowDataErr: true}, start: "BDAT 100 LAST\r\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, c, scanner := testServerAuthenticated(t, tc.be,
				server.WithEnableCHUNKING(true), server.WithDataTimeout(200*time.Millisecond))
			expect(t, c, scanner, "MAIL FROM:<root@nsa.gov>", "250 ")
			expect(t, c, scanner, "RCPT TO:<root@gchq.gov.uk>", "250 ")

			_, _ = io.WriteString(c, tc.start)
			if tc.start == "DATA\r\n" {
				requirePrefix(t, readReply(t, c, scanner), "354 ")
			}
			_, _ = io.WriteString(c, "Subject: x\r\n")
			time.Sleep(400 * time.Millisecond) // past the data timeout
			_, _ = io.WriteString(c, "NOOP\r\n")

			_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
			for scanner.Scan() {
				line := scanner.Text()
				require.False(t, strings.HasPrefix(line, "250"), "message content ran as command: %q", line)
				require.False(t, strings.HasPrefix(line, "451"), "session went on after a read error: %q", line)
			}
			require.NoError(t, scanner.Err(), "connection must be closed")
		})
	}
}

// A VRFY rejection counts for WithMaxErrors: addresses can't be probed without
// limit.
func TestServer_VerifyRejectionCounted(t *testing.T) {
	be := &backend{verifyErr: deltasmtp.NewStatus(550, deltasmtp.EnhancedCode{5, 1, 1}, "No such user").Err()}
	_, _, c, scanner := testServerAuthenticated(t, be, server.WithMaxErrors(3))
	expect(t, c, scanner, "VRFY <a@example.org>", "550 5.1.1 ")
	expect(t, c, scanner, "VRFY <b@example.org>", "550 5.1.1 ")
	expect(t, c, scanner, "VRFY <c@example.org>", "550 5.1.1 ")
	requirePrefix(t, readReply(t, c, scanner), "421 4.7.0 ")
	require.False(t, scanner.Scan())
}

// A negative status without an error is a bug of the session, it closes the
// connection like any other error, see VerifySession.
func TestServer_VerifyNegativeStatus(t *testing.T) {
	be := &backend{verifyStatus: deltasmtp.NewStatus(550, deltasmtp.EnhancedCode{5, 1, 1}, "No such user")}
	_, _, c, scanner := testServerAuthenticated(t, be)
	expect(t, c, scanner, "VRFY <a@example.org>", "421 4.4.0 ")
	require.False(t, scanner.Scan())
}

// An empty BDAT chunk without LAST is valid (RFC 3030 section 2).
func TestServer_Chunking_EmptyChunk(t *testing.T) {
	be, _, c, scanner := testServerAuthenticated(t, nil, server.WithEnableCHUNKING(true))
	expect(t, c, scanner, "MAIL FROM:<root@nsa.gov>", "250 ")
	expect(t, c, scanner, "RCPT TO:<root@gchq.gov.uk>", "250 ")
	expect(t, c, scanner, "BDAT 0", "250 ")
	_, _ = io.WriteString(c, "BDAT 3 LAST\r\nabc")
	requirePrefix(t, readReply(t, c, scanner), "250 ")
	require.Len(t, be.messages, 1)
	require.Equal(t, "abc", string(be.messages[0].Data))
}

// BDAT chunks pipelined after a rejected one aren't counted for WithMaxErrors
// until the LAST chunk; later rejected BDATs are counted again.
func TestServer_Chunking_PipelinedRejectionsCounted(t *testing.T) {
	_, _, c, scanner := testServerAuthenticated(t, nil, server.WithEnableCHUNKING(true), server.WithMaxErrors(3))

	// No transaction: every BDAT is rejected. The first is counted, the
	// pipelined chunks up to LAST aren't.
	_, _ = io.WriteString(c, "BDAT 1\r\naBDAT 1\r\nbBDAT 1\r\ncBDAT 1 LAST\r\nd")
	for range 4 {
		requirePrefix(t, readReply(t, c, scanner), "503 ")
	}
	expect(t, c, scanner, "NOOP", "250 ") // 1 error

	// A client sending rejected chunks endlessly, without LAST, is disconnected.
	_, _ = io.WriteString(c, strings.Repeat("BDAT 0\r\n", 100))
	n := 0
	for scan(t, c, scanner) {
		if strings.HasPrefix(scanner.Text(), "421 ") {
			break
		}
		requirePrefix(t, scanner.Text(), "503 ")
		n++
	}
	require.Equal(t, 1+32+1, n) // counted, uncounted ones, counted: the third error
}
