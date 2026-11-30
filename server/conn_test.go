package server_test

import (
	"strings"
	"testing"

	"github.com/uponusolutions/deltasmtp/server"
)

// A line that isn't a command is rejected, the session goes on.
func TestServerMalformedCommandLine(t *testing.T) {
	_, _, c, scanner := testServerGreeted(t, nil)
	for _, line := range []string{"HI", "HELLO", "EHLOlocalhost"} {
		expect(t, c, scanner, line, "500 5.5.2 ")
	}
	expect(t, c, scanner, "NOOP", "250 ")
}

// Known commands in the wrong state are a bad sequence (RFC 5321 section 4.2.2).
func TestServerBadSequence(t *testing.T) {
	_, _, c, scanner := testServerGreeted(t, nil)
	expect(t, c, scanner, "MAIL FROM:<a@example.org>", "503 5.5.1 ")
	expect(t, c, scanner, "RCPT TO:<a@example.org>", "503 5.5.1 ")
	expect(t, c, scanner, "FOOO", "502 5.5.1 ")

	ehlo(t, c, scanner)
	expect(t, c, scanner, "MAIL FROM:<a@example.org>", "250 ")
	expect(t, c, scanner, "MAIL FROM:<a@example.org>", "503 5.5.1 ") // nested MAIL
}

func TestServer_helo(t *testing.T) {
	_, _, c, scanner := testServerGreeted(t, nil)

	expect(t, c, scanner, "HELO localhost", "250 ")
}

func TestServer_otherCommands(t *testing.T) {
	_, _, c, scanner := testServerAuthenticated(t, nil)

	expect(t, c, scanner, "HELP", "502 ")
	expect(t, c, scanner, "VRFY test", "501 ") // no user names, see AGENTS.md
	expect(t, c, scanner, "VRFY test@a.de", "252 ")
	expect(t, c, scanner, "NOOP", "250 ")
	expect(t, c, scanner, "RSET", "250 ")
	expect(t, c, scanner, "QUIT", "221 ")
}

func TestServer_invalidCommand(t *testing.T) {
	_, _, c, scanner := testServerAuthenticated(t, nil)

	expect(t, c, scanner, "XXXX", "502 ")
}

func TestServer_tooLongLine(t *testing.T) {
	_, _, c, scanner := testServerAuthenticated(t, nil)

	expect(t, c, scanner, "MAIL FROM:<root@nsa.gov> "+strings.Repeat("A", 2*12288), "500 ")
}

func TestServer_TooLongCommand(t *testing.T) {
	maxLineLength := 2000

	_, _, c, scanner := testServerAuthenticated(t, nil, server.WithMaxLineLength(maxLineLength))

	expect(t, c, scanner, "MAIL FROM:<"+strings.Repeat("a", maxLineLength)+">", "500 5.4.0 ")
}
