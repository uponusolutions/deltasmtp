package smtpwriter

import (
	"bufio"
	"errors"
	"io"
	"strconv"
)

// ErrSize is returned if a message with a known size (a single chunk) gets more
// or fewer bytes than announced. The chunk can't be finished honestly, the
// connection has to be closed.
var ErrSize = errors.New("smtp: the message size differs from the announced size")

var (
	ending   = []byte("BDAT 0 LAST\r\n")
	prefix   = []byte("BDAT ")
	lastcrlf = []byte(" LAST\r\n")
	crlf     = []byte("\r\n")
)

// NewBdat returns a writer that can be used to write bdat commands to w.
// If size is known (> 0) the message is sent as a single chunk, otherwise
// every write is sent as its own chunk.
// The caller has to close it before the next call to a method on w.
func NewBdat(writer *bufio.Writer, read func() error, size int64) io.WriteCloser {
	d := &Bdat{}
	d.Reset(writer, read, size)
	return d
}

// Reset sets d up to write a new message like a Bdat of NewBdat. It lets a
// connection reuse its writer for every message.
func (d *Bdat) Reset(writer *bufio.Writer, read func() error, size int64) {
	*d = Bdat{
		w:             writer,
		read:          read,
		remainingSize: size,
		knownSize:     size > 0,
	}
}

// Bdat writes a message as BDAT chunks, see NewBdat.
type Bdat struct {
	w    *bufio.Writer
	read func() error
	// size still expected to be written
	remainingSize int64
	// if true then size is known, so remainingSize is respected
	knownSize bool
	// if larger then 0 bdat command is send and some bytes are left to write
	// only used if knownSize is true
	remainingChunkSize int64
	// err is sticky: after a failed or rejected chunk nothing more is sent
	// (RFC 3030 section 2: no further BDAT after a 4xx or 5xx reply).
	err error
}

// Write writes bytes as bdat chunk, or as part of the single chunk if the size
// is known. After an error, e.g. a rejected chunk, it returns that error
// without sending anything.
func (d *Bdat) Write(b []byte) (int, error) {
	if d.err != nil {
		return 0, d.err
	}
	n, err := d.writeChunks(b)
	d.err = err
	return n, err
}

func (d *Bdat) writeChunks(b []byte) (int, error) {
	// Nothing to send: without a known size an empty chunk would be "BDAT 0",
	// valid but a pointless round trip.
	if len(b) == 0 {
		return 0, nil
	}
	// Checked before anything is written: a too long message must not complete
	// the single LAST chunk cut off, the server would accept it.
	if d.knownSize && int64(len(b)) > d.remainingSize {
		return 0, ErrSize
	}
	// With a known size b continues the single chunk, otherwise it is a chunk.
	return d.writeBdat(b, d.knownSize)
}

// write writes b into the current chunk. bufio.Writer writes everything or
// returns an error.
func (d *Bdat) write(b []byte) (int, error) {
	n, err := d.w.Write(b)
	if err != nil {
		return n, err
	}

	if d.remainingChunkSize > 0 {
		d.remainingChunkSize -= int64(n)
	}
	if d.knownSize {
		d.remainingSize -= int64(n)
	}
	return n, nil
}

// writeBdat writes b as bdat command and checks return
// if size is known a single chunk with the remaining size is started
func (d *Bdat) writeBdat(b []byte, last bool) (n int, err error) {
	if d.remainingChunkSize == 0 {
		size := int64(len(b))
		if d.knownSize {
			size = d.remainingSize
			d.remainingChunkSize = size
		}
		if err = d.bdat(size, last); err != nil {
			return n, err
		}
	}

	n, err = d.write(b)
	if err != nil {
		return n, err
	}

	// Are there still bytes missing to finish bdat chunk?
	if d.remainingChunkSize > 0 {
		return n, nil
	}

	if err = d.w.Flush(); err != nil {
		return n, err
	}

	// last read is done outside of bdat reader
	if last {
		return n, nil
	}

	return n, d.read()
}

// bdat writes the command BDAT <SIZE> [LAST]\r\n
func (d *Bdat) bdat(size int64, last bool) error {
	b := append(d.w.AvailableBuffer(), prefix...)
	b = strconv.AppendInt(b, size, 10)
	if last {
		b = append(b, lastcrlf...)
	} else {
		b = append(b, crlf...)
	}
	_, err := d.w.Write(b)
	return err
}

// Close finishes the message, BDAT 0 LAST is sent if no chunk was marked as
// last. It returns the error of a failed chunk without sending anything, and
// ErrSize for a message shorter than its announced size.
func (d *Bdat) Close() error {
	if d.err != nil {
		return d.err
	}
	// The close came too early, more bytes expected
	if d.knownSize && d.remainingSize > 0 {
		d.err = ErrSize
		return d.err
	}

	// Without a known size no chunk was LAST, BDAT 0 LAST ends the message. With
	// a known size the single chunk was LAST (a size > 0 without writes is ErrSize above).
	if !d.knownSize {
		if _, err := d.w.Write(ending); err != nil {
			return err
		}
	}

	return d.w.Flush()
}
