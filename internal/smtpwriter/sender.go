package smtpwriter

import (
	"bufio"
	"cmp"
	"io"
)

// Sender writes commands (client) or replies (server) to a connection.
type Sender struct {
	*bufio.Writer
}

// NewSender returns a Sender writing to conn, writerSize 0 uses 4 KiB.
func NewSender(
	conn io.Writer,
	writerSize int,
) *Sender {
	writerSize = cmp.Or(writerSize, 4096) // default

	return &Sender{
		Writer: bufio.NewWriterSize(conn, writerSize),
	}
}
