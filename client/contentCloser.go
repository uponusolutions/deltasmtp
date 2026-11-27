package client

import (
	"errors"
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

// copyBuffers holds the buffers of ReadFrom, it would allocate 32 KB for every
// message otherwise.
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
	if d.c.session.conn == nil {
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

// CloseWithResponse closes the data closer and returns code, msg.
func (d *ContentCloser) CloseWithResponse() (*deltasmtp.Status, error) {
	if d.closed {
		return nil, errors.New("smtp: data writer closed twice")
	}
	d.closed = true

	// The writer is done with its buffer, even if closing failed or was skipped.
	defer d.releaseChunkingBuffer()

	// e.g. closed after a malformed reply to a BDAT chunk
	if d.c.session.conn == nil {
		return nil, ErrNotConnected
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

// releaseChunkingBuffer returns the buffer of the writer to chunkingBuffers.
// The writer is discarded first, it must not write into a buffer in use elsewhere,
// e.g. through Writer() if the writer was never closed.
func (d *ContentCloser) releaseChunkingBuffer() {
	if d.chunkingBuffer != nil {
		if w, ok := d.writer.(*smtpwriter.BdatBuffered); ok {
			w.Discard()
		}
		chunkingBuffers.Put(d.chunkingBuffer)
		d.chunkingBuffer = nil
	}
}

// Close closes the data closer.
func (d *ContentCloser) Close() error {
	_, err := d.CloseWithResponse()
	return err
}

// newContentCloser starts a transfer of the message content,
// the deadline of the data timeout covers the whole transfer.
func (c *Client) newContentCloser(writer io.WriteCloser) *ContentCloser {
	deadline.Set(c.session.conn, c.cfg.dataTimeout)
	c.deadline.Reset()
	return &ContentCloser{c: c, writer: writer}
}
