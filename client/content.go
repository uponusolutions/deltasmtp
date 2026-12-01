package client

import (
	"io"
	"sync"

	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/deltasmtp/internal/deadline"
	"github.com/uponusolutions/deltasmtp/internal/smtpwriter"
)

// ContentCloser writes the message content.
// The whole transfer, until the reply to the end of the message, has to finish within the data timeout.
type ContentCloser struct {
	writer io.WriteCloser
	c      *Client
	closed bool
	// chunkingBuffer is the buffer of the writer, returned to chunkingBuffers
	// once the writer is closed. Nil if the writer has none.
	chunkingBuffer *[]byte
}

// chunkingBuffers holds the buffers for chunking messages of unknown size,
// shared by all clients. A buffer is only needed while a message is written,
// so a new connection does not have to allocate (and zero) its own.
var chunkingBuffers sync.Pool

// copyBuffers holds the buffers of ReadFrom and WriteString, they would
// allocate 32 KB for every message otherwise.
var copyBuffers sync.Pool

func getCopyBuffer() *[]byte {
	if b, ok := copyBuffers.Get().(*[]byte); ok {
		return b
	}
	b := make([]byte, 32<<10)
	return &b
}

// getChunkingBuffer returns a buffer of at least size bytes from the pool,
// or a new one. A pooled buffer that is too small is left to the GC.
func getChunkingBuffer(size int) *[]byte {
	if b, ok := chunkingBuffers.Get().(*[]byte); ok && cap(*b) >= size {
		return b
	}
	b := make([]byte, size)
	return &b
}

// Write writes p as part of the message.
func (d *ContentCloser) Write(p []byte) (int, error) {
	if err := d.writable(); err != nil {
		return 0, err
	}
	n, err := d.writer.Write(p)
	d.writeFailed(err)
	return n, err
}

// WriteString writes s as part of the message, it implements io.StringWriter.
// s is written in parts through a pooled buffer, []byte(s) would copy it at once.
func (d *ContentCloser) WriteString(s string) (int, error) {
	if err := d.writable(); err != nil {
		return 0, err
	}
	buf := getCopyBuffer()
	defer copyBuffers.Put(buf)
	written := 0
	for len(s) > 0 {
		n := copy(*buf, s)
		k, err := d.writer.Write((*buf)[:n])
		written += k
		if err != nil {
			d.writeFailed(err)
			return written, err
		}
		s = s[n:]
	}
	return written, nil
}

// ReadFrom writes the message read from r, it implements io.ReaderFrom. Like
// io.Copy it prefers WriteTo of r, otherwise r is read into the chunk buffer
// (chunking without a known size) or a pooled buffer.
func (d *ContentCloser) ReadFrom(r io.Reader) (int64, error) {
	if err := d.writable(); err != nil {
		return 0, err
	}
	buf := getCopyBuffer()
	defer copyBuffers.Put(buf)
	n, err := io.CopyBuffer(d.writer, r, *buf)
	d.writeFailed(err)
	return n, err
}

// writable returns why the message can't be written anymore, nil if it can.
func (d *ContentCloser) writable() error {
	if d.closed {
		return ErrContentClosed
	}
	return d.connected()
}

// connected returns ErrNotConnected if the connection of d is gone: closed, or
// replaced by a new one (the writers of the client are shared, d would write
// into it). So it is once a following message started on the connection.
func (d *ContentCloser) connected() error {
	if d.c.session.conn == nil || d.c.content != d {
		return ErrNotConnected
	}
	return nil
}

// writeFailed closes the connection after the write error err: the message is
// only partly sent, the connection can't be used anymore. A rejected BDAT chunk
// (*deltasmtp.StatusError) leaves it in sync.
func (d *ContentCloser) writeFailed(err error) {
	if err != nil && !deltasmtp.IsStatusError(err) {
		_ = d.c.Close()
	}
}

// CloseWithResponse ends the message content and returns the reply of the server.
//
//   - Accepted: the reply (code 250) and a nil error.
//   - Rejected: a nil reply and a *deltasmtp.StatusError, also for any other code than 250.
//     The connection stays in sync, deltasmtp.IsStatusError is true. A 421 closes it
//     (the server closes it), a later command returns ErrNotConnected.
//   - Failed: a nil reply and any other error (I/O, timeout, malformed reply, ErrContentSize).
//     The client is closed, a later command returns ErrNotConnected.
//   - Closed twice: a nil reply and ErrContentClosed, the second call does nothing else.
//
// ErrNotConnected is returned if the client was closed before, e.g. after a malformed
// reply to a BDAT chunk, or the writer belongs to an earlier connection or message.
// Only the error tells success from failure, never the reply.
func (d *ContentCloser) CloseWithResponse() (*deltasmtp.Status, error) {
	if d.closed {
		return nil, ErrContentClosed
	}
	d.closed = true

	// The writer is done with its buffer, even if closing failed or was skipped.
	defer d.release()

	// e.g. closed after a malformed reply to a BDAT chunk
	if err := d.connected(); err != nil {
		return nil, err
	}

	err := d.writer.Close()
	if err != nil {
		if !deltasmtp.IsStatusError(err) {
			_ = d.c.Close()
		}
		return nil, err
	}

	status, err := d.c.receiveResponse()

	if err == nil && status.Code != 250 {
		err = status.Err()
		status = nil
	}

	return status, err
}

// release ends the message of the client and returns the buffer of the writer
// to chunkingBuffers. The writer is discarded first, it must not write into a
// buffer in use elsewhere, e.g. by a following message if the writer was never
// closed. A following message may use the writer already, with its own buffer,
// then it is left alone.
func (d *ContentCloser) release() {
	current := d.c.content == d
	if current {
		d.c.content = nil
	}
	if d.chunkingBuffer != nil {
		if w, ok := d.writer.(*smtpwriter.BdatBuffered); ok && current {
			w.Discard()
		}
		chunkingBuffers.Put(d.chunkingBuffer)
		d.chunkingBuffer = nil
	}
}

// Close finishes the message like CloseWithResponse, without the reply.
func (d *ContentCloser) Close() error {
	_, err := d.CloseWithResponse()
	return err
}

// newContentCloser starts a transfer of the message content,
// the deadline of the data timeout covers the whole transfer.
func (c *Client) newContentCloser(writer io.WriteCloser) *ContentCloser {
	deadline.Set(c.session.conn, c.cfg.dataTimeout)
	c.deadline.Reset()
	c.content = &ContentCloser{c: c, writer: writer}
	return c.content
}
