package server_test

import (
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/deltasmtp/server"
)

func TestServer(t *testing.T) {
	be, _, c, scanner := testServerAuthenticated(t, nil)

	expect(t, c, scanner, "MAIL FROM:<root@nsa.gov>", "250 ")
	expect(t, c, scanner, "RCPT TO:<root@gchq.gov.uk>", "250 ")
	expect(t, c, scanner, "DATA", "354 ")

	_, _ = io.WriteString(c, "From: root@nsa.gov\r\n")
	_, _ = io.WriteString(c, "\r\n")
	_, _ = io.WriteString(c, "Hey\r <3\r\n")
	_, _ = io.WriteString(c, "..this dot is fine\r\n")
	_, _ = io.WriteString(c, ".\r\n")
	requirePrefix(t, readReply(t, c, scanner), "250 ")

	require.Len(t, be.messages, 1)
	require.Empty(t, be.anonmsgs)
	msg := be.messages[0]
	require.Equal(t, "root@nsa.gov", msg.From)
	require.Equal(t, []string{"root@gchq.gov.uk"}, msg.To)
	require.Equal(t, "From: root@nsa.gov\r\n\r\nHey\r <3\r\n.this dot is fine\r\n", string(msg.Data))
}

func TestServerPipeline(t *testing.T) {
	be, _, c, scanner := testServerAuthenticated(t, nil)

	_, _ = io.WriteString(c,
		"MAIL FROM:<root@nsa.gov>\r\nRCPT TO:<root@gchq.gov.uk>\r\n"+
			"DATA\r\nFrom: root@nsa.gov\r\n\r\nHey\r <3\r\n..this dot is fine\r\n.\r\n",
	)
	for _, prefix := range []string{"250 ", "250 ", "354 ", "250 "} { // MAIL, RCPT, DATA, end of data
		requirePrefix(t, readReply(t, c, scanner), prefix)
	}

	require.Len(t, be.messages, 1)
	require.Empty(t, be.anonmsgs)
	msg := be.messages[0]
	require.Equal(t, "root@nsa.gov", msg.From)
	require.Equal(t, []string{"root@gchq.gov.uk"}, msg.To)
	require.Equal(t, "From: root@nsa.gov\r\n\r\nHey\r <3\r\n.this dot is fine\r\n", string(msg.Data))
}

func TestServer_LFDotLF(t *testing.T) {
	be, _, c, scanner := testServerAuthenticated(t, nil)

	expect(t, c, scanner, "MAIL FROM:<root@nsa.gov>", "250 ")
	expect(t, c, scanner, "RCPT TO:<root@gchq.gov.uk>", "250 ")
	expect(t, c, scanner, "DATA", "354 ")

	_, _ = io.WriteString(c, "From: root@nsa.gov\r\n")
	_, _ = io.WriteString(c, "\r\n")
	_, _ = io.WriteString(c, "hey\r\n")
	_, _ = io.WriteString(c, "\n.\n")
	_, _ = io.WriteString(c, "this is going to break your server\r\n")
	_, _ = io.WriteString(c, ".\r\n")
	requirePrefix(t, readReply(t, c, scanner), "250 ")

	require.Len(t, be.messages, 1)
	require.Empty(t, be.anonmsgs)
	require.Equal(t, "From: root@nsa.gov\r\n\r\nhey\r\n\n.\nthis is going to break your server\r\n",
		string(be.messages[0].Data))
}

func TestServer_EmptyMessage(t *testing.T) {
	be, _, c, scanner := testServerAuthenticated(t, nil)

	expect(t, c, scanner, "MAIL FROM:<root@nsa.gov>", "250 ")
	expect(t, c, scanner, "RCPT TO:<root@gchq.gov.uk>", "250 ")
	expect(t, c, scanner, "DATA", "354 ")
	expect(t, c, scanner, "\r\n\r\n.", "250 ")

	require.Len(t, be.messages, 1)
	require.Empty(t, be.anonmsgs)
	require.Equal(t, "\r\n\r\n", string(be.messages[0].Data))
}

func TestServer_tooLongMessage(t *testing.T) {
	be, _, c, scanner := testServerAuthenticated(t, nil, server.WithMaxMessageBytes(50))

	send(t, c, scanner, "MAIL FROM:<root@nsa.gov>")
	send(t, c, scanner, "RCPT TO:<root@gchq.gov.uk>")
	send(t, c, scanner, "DATA")

	_, _ = io.WriteString(c, "This is a very long message.\r\n")
	_, _ = io.WriteString(c, "Much longer than you can possibly imagine.\r\n")
	_, _ = io.WriteString(c, "And much longer than the server's MaxMessageBytes.\r\n")
	_, _ = io.WriteString(c, ".\r\n")
	requirePrefix(t, readReply(t, c, scanner), "552 ")

	require.Empty(t, be.messages)
	require.Empty(t, be.anonmsgs)
}

// See https://www.postfix.org/smtp-smuggling.html
func TestServer_smtpSmuggling(t *testing.T) {
	cases := []struct {
		name     string
		lines    []string
		expected string
	}{
		{
			name: "<CR><LF>.<LF>",
			lines: []string{
				"This is a message with an SMTP smuggling dot:\r\n",
				".\n",
				"Final dot comes after.\r\n",
				".\r\n",
			},
			expected: "This is a message with an SMTP smuggling dot:\r\n\nFinal dot comes after.\r\n",
		},
		{
			name: "<LF>.<CR><LF>",
			lines: []string{
				"This is a message with an SMTP smuggling dot:\n", // not a line on its own
				".\r\n",
				"Final dot comes after.\r\n",
				".\r\n",
			},
			expected: "This is a message with an SMTP smuggling dot:\n.\r\nFinal dot comes after.\r\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			be, _, c, scanner := testServerAuthenticated(t, nil)

			send(t, c, scanner, "MAIL FROM:<root@nsa.gov>")
			send(t, c, scanner, "RCPT TO:<root@gchq.gov.uk>")
			send(t, c, scanner, "DATA")

			for _, line := range tc.lines {
				_, _ = io.WriteString(c, line)
			}
			requirePrefix(t, readReply(t, c, scanner), "250 ")

			require.Len(t, be.messages, 1)
			require.Equal(t, tc.expected, string(be.messages[0].Data))
		})
	}
}

// The readers of the message content are reused for every message of a
// session. A rejected message must not leave state behind for the next one:
// a failed BDAT transfer must not end the next one after its first chunk, a
// DATA rejected before the 354 reply must not suppress it for the next one.
func TestServer_MessagesInOneSession(t *testing.T) {
	failed := deltasmtp.NewStatus(555, deltasmtp.EnhancedCode{5, 0, 0}, "I failed").Err()
	be := &backend{dataErrQueue: []error{failed, nil, failed, nil, nil, nil}}
	be, _, c, scanner := testServerAuthenticated(t, be, server.WithEnableCHUNKING(true))

	envelope := func() {
		t.Helper()
		expect(t, c, scanner, "MAIL FROM:<root@nsa.gov>", "250 ")
		expect(t, c, scanner, "RCPT TO:<root@gchq.gov.uk>", "250 ")
	}
	// chunk sends a BDAT chunk as it is, expect would append a CRLF to it.
	chunk := func(raw, prefix string) {
		t.Helper()
		_, _ = io.WriteString(c, raw)
		requirePrefix(t, readReply(t, c, scanner), prefix)
	}

	// BDAT rejected by the backend.
	envelope()
	chunk("BDAT 8\r\nHey <3\r\n", "555 5.0.0 I failed")

	// BDAT in two chunks.
	envelope()
	chunk("BDAT 4\r\nHey ", "250 2.0.0 Continue")
	chunk("BDAT 4 LAST\r\n<3\r\n", "250 ")

	// DATA rejected by the backend before the 354 reply, the transaction stays
	// open.
	envelope()
	expect(t, c, scanner, "DATA", "555 5.0.0 I failed")

	// DATA in the same transaction, with a stuffed dot.
	expect(t, c, scanner, "DATA", "354 ")
	expect(t, c, scanner, "..dot\r\n.", "250 ")

	// DATA after DATA.
	envelope()
	expect(t, c, scanner, "DATA", "354 ")
	expect(t, c, scanner, "again\r\n.", "250 ")

	// BDAT after DATA.
	envelope()
	chunk("BDAT 5 LAST\r\nBye\r\n", "250 ")

	require.Len(t, be.messages, 4)
	require.Equal(t, "Hey <3\r\n", string(be.messages[0].Data))
	require.Equal(t, ".dot\r\n", string(be.messages[1].Data))
	require.Equal(t, "again\r\n", string(be.messages[2].Data))
	require.Equal(t, "Bye\r\n", string(be.messages[3].Data))
}

// TestServer_MultiDigitEnhancedCode checks that a backend's enhanced code with a
// multi-digit detail (RFC 3463, e.g. Gmail's 5.7.26) goes out unchanged on every line.
func TestServer_MultiDigitEnhancedCode(t *testing.T) {
	rejected := deltasmtp.NewStatusLines(550, deltasmtp.EnhancedCode{5, 7, 26}, []string{"DMARC", "policy"}).Err()
	_, c, scanner := limitTestServer(t, &backend{rejectAfterOpen: rejected}, 0)

	expect(t, c, scanner, "DATA", "354 ")
	require.Equal(t, "550-5.7.26 DMARC", send(t, c, scanner, "Hello\r\n."))
	require.Equal(t, "550 5.7.26 policy", readReply(t, c, scanner))
}

// A queue id too long for a reply line (512 octets with CRLF, RFC 5321 section
// 4.5.3.1.5) is cut, not within a UTF-8 character.
func TestServerLongQueueID(t *testing.T) {
	for _, tc := range []struct{ id, want string }{
		{"short", "250 2.0.0 OK: queued as short"},
		{strings.Repeat("a", 486), "250 2.0.0 OK: queued as " + strings.Repeat("a", 486)},
		{strings.Repeat("a", 487), "250 2.0.0 OK: queued as " + strings.Repeat("a", 483) + "..."},
		{strings.Repeat("a", 482) + "äbcd", "250 2.0.0 OK: queued as " + strings.Repeat("a", 482) + "..."},
	} {
		_, _, c, scanner := testServerAuthenticated(t, &backend{queueID: tc.id})
		expect(t, c, scanner, "MAIL FROM:<a@example.com>", "250 ")
		expect(t, c, scanner, "RCPT TO:<b@example.com>", "250 ")
		expect(t, c, scanner, "DATA", "354 ")
		reply := send(t, c, scanner, "Subject: x\r\n\r\nbody\r\n.")
		require.Equal(t, tc.want, reply)
		require.LessOrEqual(t, len(reply)+2, 512)
	}
}
