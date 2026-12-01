package server_test

import (
	"io"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/deltasmtp/server"
)

// The server always propagates that it is supporting pipelining.
// If the client uses pipelining, MAIL FROM and RCPT TO and BDAT can happen in the same group.
// Which means when the server receives a BDAT command
//  - before MAIL FROM (or after a failed MAIL FROM - pipelining)
//  - before any RCPT TO (or after only failed RCPT TO - pipelining)
// The server needs to read and discard the chunk.

// TestServerChunkingDefault checks that CHUNKING is advertised by default and
// can be disabled.
func TestServerChunkingDefault(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts []server.Option
		want bool
	}{
		{name: "default", want: true},
		{name: "disabled", opts: []server.Option{server.WithEnableCHUNKING(false)}, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, _, _, caps := testServerEhlo(t, nil, tc.opts...)

			require.Equal(t, tc.want, caps["CHUNKING"], "CHUNKING advertised")
		})
	}
}

// TestServerBdatDiscard checks if a BDAT chunk is discarded if it is issued directly after connection.
func TestServerBdatDiscard(t *testing.T) {
	_, _, c, scanner, caps := testServerEhlo(t, nil, server.WithEnableCHUNKING(true))
	require.True(t, caps["CHUNKING"], "server does not advertise CHUNKING")

	// MAIL FROM as chunk content
	_, _ = io.WriteString(c, "BDAT 9 LAST\r\nMAIL FROM")
	requirePrefix(t, readReply(t, c, scanner), "5")

	// If the BDAT chunk isn't discarded, MAIL FROM is executed as command:
	// 501 5.5.2 Was expecting MAIL arg syntax of FROM:<address>
	expect(t, c, scanner, "NOOP", "250 2.0.0")
}

// TestServerBdatDiscard checks if a BDAT chunk is discarded if it is issued without recipients.
func TestServerBdatNoRecipientsDiscard(t *testing.T) {
	_, _, c, scanner, caps := testServerEhlo(t, nil, server.WithEnableCHUNKING(true))
	require.True(t, caps["CHUNKING"], "server does not advertise CHUNKING")

	expect(t, c, scanner, "MAIL FROM:<alice@wonderland.book>", "250 2.0.0")

	// RCPT TO as chunk content
	_, _ = io.WriteString(c, "BDAT 7 LAST\r\nRCPT TO")
	requirePrefix(t, readReply(t, c, scanner), "5")

	// If the BDAT chunk isn't discarded, RCPT TO is executed as command.
	expect(t, c, scanner, "NOOP", "250 2.0.0")
}

// writeSlowly writes s in parts with pauses, taking longer in total than the read timeout.
func writeSlowly(c net.Conn, s string, parts int, pause time.Duration) {
	step := len(s) / parts
	for i := range parts - 1 {
		_, _ = io.WriteString(c, s[i*step:(i+1)*step])
		time.Sleep(pause)
	}
	_, _ = io.WriteString(c, s[(parts-1)*step:])
}

// BDAT uses the data timeout, a chunk taking longer than the read timeout must succeed.
func TestServerBdatCommandTimeoutSlowChunk(t *testing.T) {
	be, _, c, scanner, _ := testServerEhlo(t, nil,
		server.WithEnableCHUNKING(true), server.WithCommandTimeout(150*time.Millisecond))

	send(t, c, scanner, "MAIL FROM:<alice@wonderland.book>")
	send(t, c, scanner, "RCPT TO:<bob@wonderland.book>")

	body := "From: alice@wonderland.book\r\n\r\nslow but steady\r\n"
	_, _ = io.WriteString(c, "BDAT "+strconv.Itoa(len(body))+" LAST\r\n")
	writeSlowly(c, body, 6, 50*time.Millisecond)

	requirePrefix(t, readReply(t, c, scanner), "250 ")
	require.Len(t, be.anonmsgs, 1)
	require.NotNil(t, be.anonmsgs[0].Data)
}

// Discarding a BDAT chunk uses the data timeout, it may take longer than the read timeout.
func TestServerBdatCommandTimeoutSlowDiscard(t *testing.T) {
	_, _, c, scanner, _ := testServerEhlo(t, nil,
		server.WithEnableCHUNKING(true), server.WithCommandTimeout(150*time.Millisecond))

	send(t, c, scanner, "MAIL FROM:<alice@wonderland.book>")

	// no recipients, the chunk gets discarded
	body := strings.Repeat("x", 60)
	_, _ = io.WriteString(c, "BDAT "+strconv.Itoa(len(body))+" LAST\r\n")
	writeSlowly(c, body, 6, 50*time.Millisecond)

	requirePrefix(t, readReply(t, c, scanner), "5")
	expect(t, c, scanner, "NOOP", "250 ")
}

// A client going silent in the middle of a BDAT chunk is disconnected after the data timeout.
func TestServerBdatDataTimeoutStalled(t *testing.T) {
	_, _, c, scanner, _ := testServerEhlo(t, nil,
		server.WithEnableCHUNKING(true), server.WithDataTimeout(100*time.Millisecond))

	send(t, c, scanner, "MAIL FROM:<alice@wonderland.book>")
	send(t, c, scanner, "RCPT TO:<bob@wonderland.book>")

	_, _ = io.WriteString(c, "BDAT 100 LAST\r\nonly a part")
	requirePrefix(t, readReply(t, c, scanner), "421 4.4.2 ")
}

// The data timeout covers all chunks of a BDAT transfer, including the command lines in between.
func TestServerBdatDataTimeoutWholeTransfer(t *testing.T) {
	_, _, c, scanner, _ := testServerEhlo(t, nil,
		server.WithEnableCHUNKING(true), server.WithDataTimeout(150*time.Millisecond))

	send(t, c, scanner, "MAIL FROM:<alice@wonderland.book>")
	send(t, c, scanner, "RCPT TO:<bob@wonderland.book>")

	// every chunk is fast, but the transfer as a whole is too slow
	for i := range 10 {
		_, _ = io.WriteString(c, "BDAT 3\r\nabc")
		reply := readReply(t, c, scanner)
		if strings.HasPrefix(reply, "421 4.4.2 ") {
			require.NotZero(t, i, "first chunk should be accepted")
			return
		}
		requirePrefix(t, reply, "250 ")
		time.Sleep(50 * time.Millisecond)
	}
	require.FailNow(t, "expected the data timeout to end the BDAT transfer")
}

func TestServer_Chunking(t *testing.T) {
	be, _, c, scanner := testServerAuthenticated(t, nil, server.WithEnableCHUNKING(true))

	expect(t, c, scanner, "MAIL FROM:<root@nsa.gov>", "250 ")
	expect(t, c, scanner, "RCPT TO:<root@gchq.gov.uk>", "250 ")

	_, _ = io.WriteString(c, "BDAT 8\r\n")
	_, _ = io.WriteString(c, "Hey <3\r\n")
	requirePrefix(t, readReply(t, c, scanner), "250 ")

	_, _ = io.WriteString(c, "BDAT 8 LAST\r\n")
	_, _ = io.WriteString(c, "Hey :3\r\n")
	requirePrefix(t, readReply(t, c, scanner), "250 ")

	require.Len(t, be.messages, 1)
	require.Empty(t, be.anonmsgs)
	msg := be.messages[0]
	require.Equal(t, "root@nsa.gov", msg.From)
	require.Equal(t, []string{"root@gchq.gov.uk"}, msg.To)
	require.Equal(t, "Hey <3\r\nHey :3\r\n", string(msg.Data))
}

func TestServer_Chunking_Large(t *testing.T) {
	be, _, c, scanner := testServerAuthenticated(t, nil, server.WithEnableCHUNKING(true), server.WithMaxLineLength(100))

	largeMessage := strings.Repeat("a", 5000)

	expect(t, c, scanner, "MAIL FROM:<root@nsa.gov>", "250 ")
	expect(t, c, scanner, "RCPT TO:<root@gchq.gov.uk>", "250 ")

	_, _ = io.WriteString(c, "BDAT "+strconv.Itoa(len(largeMessage)+2)+"\r\n")
	_, _ = io.WriteString(c, largeMessage+"\r\n")
	requirePrefix(t, readReply(t, c, scanner), "250 ")

	_, _ = io.WriteString(c, "BDAT 8 LAST\r\n")
	_, _ = io.WriteString(c, "Hey :3\r\n")
	requirePrefix(t, readReply(t, c, scanner), "250 ")

	require.Len(t, be.messages, 1)
	require.Empty(t, be.anonmsgs)
	msg := be.messages[0]
	require.Equal(t, "root@nsa.gov", msg.From)
	require.Equal(t, []string{"root@gchq.gov.uk"}, msg.To)
	require.Equal(t, largeMessage+"\r\nHey :3\r\n", string(msg.Data))
}

func TestServer_Chunking_Reset(t *testing.T) {
	be, _, c, scanner := testServerAuthenticated(t, nil, server.WithEnableCHUNKING(true))
	be.dataErrors = make(chan error, 10)

	expect(t, c, scanner, "MAIL FROM:<root@nsa.gov>", "250 ")
	expect(t, c, scanner, "RCPT TO:<root@gchq.gov.uk>", "250 ")

	_, _ = io.WriteString(c, "BDAT 8\r\n")
	_, _ = io.WriteString(c, "Hey <3\r\n")
	requirePrefix(t, readReply(t, c, scanner), "250 ")

	// Client changed its mind... Note, in this case Data method error is discarded and not returned to the cilent.
	expect(t, c, scanner, "RSET", "250 ")
	require.ErrorIs(t, <-be.dataErrors, deltasmtp.ErrBDATReset)

	send(t, c, scanner, "MAIL FROM: root@nsa.gov")
	send(t, c, scanner, "RCPT TO:<root@gchq.gov.uk>")
	send(t, c, scanner, "DATA")
	expect(t, c, scanner, "Hey <3\r\n.", "250 ")

	require.Len(t, be.messages, 1)
	require.Empty(t, be.anonmsgs)
}

func TestServer_Chunking_Close(t *testing.T) {
	be, _, c, scanner := testServerAuthenticated(t, nil, server.WithEnableCHUNKING(true))
	be.dataErrors = make(chan error, 10)

	expect(t, c, scanner, "MAIL FROM:<root@nsa.gov>", "250 ")
	expect(t, c, scanner, "RCPT TO:<root@gchq.gov.uk>", "250 ")

	_, _ = io.WriteString(c, "BDAT 8\r\n")
	_, _ = io.WriteString(c, "Hey <3\r\n")
	requirePrefix(t, readReply(t, c, scanner), "250 ")

	// Client changed its mind... Note, in this case Data method error is discarded and not returned to the cilent.
	expect(t, c, scanner, "QUIT", "221 ")
	require.ErrorIs(t, <-be.dataErrors, deltasmtp.ErrBDATQuit)
}

func TestServer_Chunking_ClosedInTheMiddle(t *testing.T) {
	be := &backend{dataErrors: make(chan error, 10), closeErrors: make(chan error, 1)}
	_, _, c, scanner := testServerAuthenticated(t, be, server.WithEnableCHUNKING(true))

	expect(t, c, scanner, "MAIL FROM:<root@nsa.gov>", "250 ")
	expect(t, c, scanner, "RCPT TO:<root@gchq.gov.uk>", "250 ")

	_, _ = io.WriteString(c, "BDAT 8\r\n")
	_, _ = io.WriteString(c, "Hey <")

	// Bye!
	_ = c.Close()

	require.ErrorIs(t, <-be.dataErrors, io.ErrUnexpectedEOF)
	// The session learns that the connection broke, it didn't end cleanly.
	require.ErrorIs(t, <-be.closeErrors, io.ErrUnexpectedEOF)
}

func TestServer_Chunking_EarlyError(t *testing.T) {
	be, _, c, scanner := testServerAuthenticated(t, nil, server.WithEnableCHUNKING(true))

	be.dataErr = deltasmtp.NewStatus(555, deltasmtp.EnhancedCode{5, 0, 0}, "I failed").Err()

	expect(t, c, scanner, "MAIL FROM:<root@nsa.gov>", "250 ")
	expect(t, c, scanner, "RCPT TO:<root@gchq.gov.uk>", "250 ")

	_, _ = io.WriteString(c, "BDAT 8\r\n")
	_, _ = io.WriteString(c, "Hey <3\r\n")
	requirePrefix(t, readReply(t, c, scanner), "555 5.0.0 I failed")
}

func TestServer_Chunking_EarlyErrorDuringChunk(t *testing.T) {
	be, _, c, scanner := testServerAuthenticated(t, nil, server.WithEnableCHUNKING(true))

	be.dataErr = deltasmtp.NewStatus(555, deltasmtp.EnhancedCode{5, 0, 0}, "I failed").Err()

	expect(t, c, scanner, "MAIL FROM:<root@nsa.gov>", "250 ")
	expect(t, c, scanner, "RCPT TO:<root@gchq.gov.uk>", "250 ")

	_, _ = io.WriteString(c, "BDAT 8\r\n")
	_, _ = io.WriteString(c, "Hey <3\r\n")

	// Noop is send before failure has read, to check if pipelining is working.
	_, _ = io.WriteString(c, "NOOP\r\n")

	requirePrefix(t, readReply(t, c, scanner), "555 5.0.0 I failed")

	// See that command stream state is not corrupted e.g. server is still not
	// waiting for remaining chunk octets.
	requirePrefix(t, readReply(t, c, scanner), "250 ")
}

func TestServer_Chunking_tooLongMessage(t *testing.T) {
	be, _, c, scanner := testServerAuthenticated(t, nil, server.WithMaxMessageBytes(50), server.WithEnableCHUNKING(true))

	send(t, c, scanner, "MAIL FROM:<root@nsa.gov>")
	send(t, c, scanner, "RCPT TO:<root@gchq.gov.uk>")
	_, _ = io.WriteString(c, "BDAT 30\r\n")
	_, _ = io.WriteString(c, "This is a very long message.\r\n")
	scanOk(t, c, scanner)

	_, _ = io.WriteString(c, "BDAT 96 LAST\r\n")
	_, _ = io.WriteString(c, "Much longer than you can possibly imagine.\r\n")
	_, _ = io.WriteString(c, "And much longer than the server's MaxMessageBytes.\r\n")
	requirePrefix(t, readReply(t, c, scanner), "552 ")

	require.Empty(t, be.messages)
	require.Empty(t, be.anonmsgs)
}

func TestServer_Chunking_Binarymime(t *testing.T) {
	be, _, c, scanner := testServerAuthenticated(t, nil,
		server.WithEnableBINARYMIME(true),
		server.WithEnableCHUNKING(true),
	)

	expect(t, c, scanner, "MAIL FROM:<root@nsa.gov> BODY=BINARYMIME", "250 ")
	expect(t, c, scanner, "RCPT TO:<root@gchq.gov.uk>", "250 ")

	_, _ = io.WriteString(c, "BDAT 8\r\n")
	_, _ = io.WriteString(c, "Hey <3\r\n")
	requirePrefix(t, readReply(t, c, scanner), "250 ")

	_, _ = io.WriteString(c, "BDAT 8 LAST\r\n")
	_, _ = io.WriteString(c, "Hey :3\r\n")
	requirePrefix(t, readReply(t, c, scanner), "250 ")

	require.Len(t, be.messages, 1)
	require.Empty(t, be.anonmsgs)
	msg := be.messages[0]
	require.Equal(t, "root@nsa.gov", msg.From)
	require.Equal(t, []string{"root@gchq.gov.uk"}, msg.To)
	require.Equal(t, "Hey <3\r\nHey :3\r\n", string(msg.Data))
}

// TestServerBdatThenData checks that DATA after a BDAT chunk of the same
// transaction is rejected with 503 (RFC 3030 section 2) and ends the transaction.
func TestServerBdatThenData(t *testing.T) {
	be, _, c, scanner, _ := testServerEhlo(t, nil)

	send(t, c, scanner, "MAIL FROM:<root@nsa.gov>")
	send(t, c, scanner, "RCPT TO:<root@gchq.gov.uk>")
	_, _ = io.WriteString(c, "BDAT 5\r\nHello")
	requirePrefix(t, readReply(t, c, scanner), "250 2.0.0 Continue")
	_, _ = io.WriteString(c, "DATA\r\n")
	requirePrefix(t, readReply(t, c, scanner), "503 5.5.1 ")

	// The transaction is over: no recipient, nothing was accepted.
	expect(t, c, scanner, "RCPT TO:<root@gchq.gov.uk>", "503 5.5.1 ")
	require.Empty(t, be.anonmsgs)
}

// TestServerBdatAfterLast checks that BDAT after BDAT LAST is rejected with 503
// (RFC 3030 section 2) and its chunk discarded.
func TestServerBdatAfterLast(t *testing.T) {
	_, _, c, scanner, _ := testServerEhlo(t, nil)

	send(t, c, scanner, "MAIL FROM:<root@nsa.gov>")
	send(t, c, scanner, "RCPT TO:<root@gchq.gov.uk>")
	_, _ = io.WriteString(c, "BDAT 5 LAST\r\nHello")
	requirePrefix(t, readReply(t, c, scanner), "250 ")
	_, _ = io.WriteString(c, "BDAT 4 LAST\r\nNOOP")
	requirePrefix(t, readReply(t, c, scanner), "503 5.5.1 ")
	expect(t, c, scanner, "NOOP", "250 2.0.0")
}

// A backend may accept without reading the message. What the client sends
// instead of the next chunk, read while the rest is discarded, still ends the
// transfer: the message isn't accepted.
func TestServerBdatUnreadThenAbort(t *testing.T) {
	for _, tc := range []struct {
		name, cmd, reply string
	}{
		{name: "Reset", cmd: "RSET", reply: "250 2.0.0 Session reset"},
		{name: "Quit", cmd: "QUIT", reply: "221 "},
		{name: "Unexpected", cmd: "NOOP", reply: "503 5.5.1 "},
		{name: "MalformedBdat", cmd: "BDAT 0 FIRST", reply: "501 5.5.4 "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, c, scanner := testServerAuthenticated(t, &backend{acceptUnread: true}, server.WithEnableCHUNKING(true))

			expect(t, c, scanner, "MAIL FROM:<root@nsa.gov>", "250 ")
			expect(t, c, scanner, "RCPT TO:<root@gchq.gov.uk>", "250 ")
			_, _ = io.WriteString(c, "BDAT 4\r\nabcd")
			requirePrefix(t, readReply(t, c, scanner), "250 2.0.0 Continue")
			expect(t, c, scanner, tc.cmd, tc.reply)
		})
	}
}

// The chunk of a rejected BDAT command is skipped, it isn't read as commands.
func TestServerBdatRejectedSkipsChunk(t *testing.T) {
	for _, tc := range []struct {
		name, line string
		envelope   bool
		opts       []server.Option
	}{
		{name: "TooManyArgs", line: "BDAT 6 LAST X", envelope: true},
		{name: "UnknownArg", line: "BDAT 6 FIRST", envelope: true},
		{name: "NoRecipients", line: "BDAT 6 LAST"},
		{name: "ChunkingDisabled", line: "BDAT 6 LAST X", opts: []server.Option{server.WithEnableCHUNKING(false)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := append([]server.Option{server.WithEnableCHUNKING(true)}, tc.opts...)
			_, _, c, scanner := testServerAuthenticated(t, nil, opts...)

			if tc.envelope {
				expect(t, c, scanner, "MAIL FROM:<root@nsa.gov>", "250 ")
				expect(t, c, scanner, "RCPT TO:<root@gchq.gov.uk>", "250 ")
			}
			_, _ = io.WriteString(c, tc.line+"\r\nRSET\r\n")
			reply := readReply(t, c, scanner)
			require.Regexp(t, `^5\d\d `, reply)
			// The next reply is the one to NOOP, not to the RSET of the chunk.
			expect(t, c, scanner, "NOOP", "250 2.0.0 I have successfully done nothing")
		})
	}
}

// A chunk that can't be skipped closes the connection after the reply: its
// size can't be parsed (the connection is out of sync), or it is larger than
// the maximum message size (a size over 32 bits is valid, RFC 3030 sets no
// maximum). At the first chunk and between chunks.
func TestServerBdatCloses(t *testing.T) {
	for _, tc := range []struct {
		name, line, reply string
		chunk             bool // a chunk was sent before
	}{
		{name: "MalformedSize", line: "BDAT 6x LAST", reply: "501 5.5.4 Malformed size argument"},
		{name: "MalformedSizeNextChunk", line: "BDAT x", reply: "501 5.5.4 Malformed size argument", chunk: true},
		{name: "HugeChunk", line: "BDAT 5000000000 LAST", reply: "552 "},
		{name: "HugeChunkNextChunk", line: "BDAT 5000000000 LAST", reply: "552 ", chunk: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, c, scanner := testServerAuthenticated(t, nil, server.WithEnableCHUNKING(true))

			expect(t, c, scanner, "MAIL FROM:<root@nsa.gov>", "250 ")
			expect(t, c, scanner, "RCPT TO:<root@gchq.gov.uk>", "250 ")
			if tc.chunk {
				_, _ = io.WriteString(c, "BDAT 3\r\nabc")
				requirePrefix(t, readReply(t, c, scanner), "250 ")
			}
			expect(t, c, scanner, tc.line, tc.reply)
			require.False(t, scanner.Scan(), "the connection is closed")
		})
	}
}

// RFC 3030: a malformed first BDAT chunk fails the transaction. A LAST chunk
// pipelined after it is discarded and rejected, it isn't accepted as the whole
// message; the session is reset like after RSET.
func TestServerBdatMalformedFirstChunkEndsTransaction(t *testing.T) {
	for _, line := range []string{"BDAT 6 FIRST", "BDAT 6 LAST X", "BDAT 6 last last"} {
		t.Run(line, func(t *testing.T) {
			resets := make(chan bool, 4)
			be, _, c, scanner := testServerAuthenticated(t, &backend{resets: resets}, server.WithEnableCHUNKING(true))
			expect(t, c, scanner, "MAIL FROM:<root@nsa.gov>", "250 ")
			expect(t, c, scanner, "RCPT TO:<root@gchq.gov.uk>", "250 ")

			_, _ = io.WriteString(c, line+"\r\nPart1\nBDAT 6 LAST\r\nPart2\n")
			requirePrefix(t, readReply(t, c, scanner), "501 ")
			require.Equal(t, "503 5.5.1 Bad sequence of commands", readReply(t, c, scanner))
			require.False(t, <-resets, "Session.Reset after the malformed chunk")

			// The connection is in sync: a new transaction works.
			expect(t, c, scanner, "NOOP", "250 2.0.0")
			expect(t, c, scanner, "MAIL FROM:<root@nsa.gov>", "250 ")
			expect(t, c, scanner, "RCPT TO:<root@gchq.gov.uk>", "250 ")
			_, _ = io.WriteString(c, "BDAT 5 LAST\r\nWhole")
			requirePrefix(t, readReply(t, c, scanner), "250 ")
			require.Len(t, be.messages, 1)
			require.Equal(t, "Whole", string(be.messages[0].Data))
		})
	}
}

// Without CHUNKING a malformed BDAT is only rejected, it doesn't end the
// transaction: DATA after it sends the message.
func TestServerBdatMalformedWithoutChunkingKeepsTransaction(t *testing.T) {
	resets := make(chan bool, 4)
	be, _, c, scanner := testServerAuthenticated(t, &backend{resets: resets}, server.WithEnableCHUNKING(false))
	expect(t, c, scanner, "MAIL FROM:<root@nsa.gov>", "250 ")
	expect(t, c, scanner, "RCPT TO:<root@gchq.gov.uk>", "250 ")

	_, _ = io.WriteString(c, "BDAT 6 FIRST\r\nPart1\n")
	requirePrefix(t, readReply(t, c, scanner), "501 ")
	select {
	case <-resets:
		require.Fail(t, "Session.Reset after a BDAT without CHUNKING")
	default:
	}

	expect(t, c, scanner, "DATA", "354 ")
	expect(t, c, scanner, "Hello\r\n.", "250 ")
	require.Len(t, be.messages, 1)
}

// A bare BDAT after a rejected chunk ends the uncounted pipeline (lastBdat
// treats it as malformed), it doesn't look at the BDAT line before it: the
// next rejected chunk is counted for WithMaxErrors.
func TestServerBdatBareLineEndsUncountedPipeline(t *testing.T) {
	_, _, c, scanner := testServerAuthenticated(t, nil, server.WithEnableCHUNKING(true), server.WithMaxErrors(2))

	_, _ = io.WriteString(c, "BDAT 5\r\nabcde")
	requirePrefix(t, readReply(t, c, scanner), "503 ")    // counted: 1
	requirePrefix(t, send(t, c, scanner, "BDAT"), "501 ") // in the pipeline: uncounted
	_, _ = io.WriteString(c, "BDAT 5\r\nabcde")
	requirePrefix(t, readReply(t, c, scanner), "503 ") // counted: 2
	requirePrefix(t, readReply(t, c, scanner), "421 ")
}
