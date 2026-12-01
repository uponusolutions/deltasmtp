package smtpreader

import (
	"errors"
	"io"
	"strconv"
	"strings"

	"github.com/uponusolutions/deltasmtp"
)

// Bdat reads a message sent in BDAT chunks (RFC 3030). The zero value is
// unusable, it is set up by NewBdat or Reset.
type Bdat struct {
	size            int64 // bytes left in the current chunk
	last            bool
	bytesReceived   int64
	maxMessageBytes int64
	input           io.Reader
	nextCommand     func() (string, string, error)
	err             error // sticky, see Read
}

// OutOfSyncError rejects a BDAT command whose chunk size can't be parsed: the
// end of the chunk is unknown, it can't be skipped. The connection is out of
// sync, it must be closed after the reply. It doesn't unwrap to its
// *deltasmtp.StatusError, so it isn't taken for a rejection the session survives.
type OutOfSyncError struct{ *deltasmtp.StatusError }

func (e OutOfSyncError) Error() string { return e.StatusError.Error() }

// Is reports whether target is the rejection, for errors.Is.
func (e OutOfSyncError) Is(target error) bool { return target == e.StatusError }

// BdatArg parses the arguments of a BDAT command. An error is a 501 rejection.
// The size is parsed first: with a rejection the chunk size is still returned,
// the chunk is on the wire and has to be skipped. If the size itself can't be
// parsed, the error is an OutOfSyncError.
func BdatArg(arg string) (int64, bool, error) {
	// An array instead of strings.Fields avoids an allocation per chunk.
	var args [2]string
	n := 0
	for f := range strings.FieldsSeq(arg) {
		if n < len(args) {
			args[n] = f
		}
		n++
	}
	if n == 0 { // no chunk size: the client sent no chunk
		return 0, true, deltasmtp.ErrBDATMissingSize
	}

	// ParseUint instead of Atoi so we will not accept negative values. A size
	// of 0 is valid, also without LAST (RFC 3030 section 2: chunk-size = 1*DIGIT).
	// RFC 3030 sets no maximum, 63 bits fit an int64.
	size, err := strconv.ParseUint(args[0], 10, 63)
	if err != nil {
		return 0, true, OutOfSyncError{deltasmtp.ErrBDATMalformedSize}
	}

	switch {
	case n > 2:
		return int64(size), true, deltasmtp.ErrBDATTooManyArgs
	case n == 2 && !strings.EqualFold(args[1], "LAST"):
		return int64(size), true, deltasmtp.ErrBDATUnknownArg
	}
	return int64(size), n == 2, nil
}

// NewBdat creates a new bdat reader.
func NewBdat(size int64, last bool, maxMessageBytes int64, input io.Reader, nextCommand func() (string, string, error)) io.Reader {
	d := &Bdat{}
	d.Reset(size, last, maxMessageBytes, input, nextCommand)
	return d
}

// Reset sets d up to read a new message like a Bdat of NewBdat. It lets a
// connection reuse its reader for every message.
func (d *Bdat) Reset(size int64, last bool, maxMessageBytes int64, input io.Reader, nextCommand func() (string, string, error)) {
	*d = Bdat{
		maxMessageBytes: maxMessageBytes,
		size:            size,
		last:            last,
		input:           input,
		nextCommand:     nextCommand,
	}
}

// Read reads the chunks, the BDAT command of each following chunk is read by
// nextCommand. An error is sticky: every further Read returns it again, so a
// backend reading on after an error (e.g. a malformed BDAT command, RSET or
// QUIT instead of the next chunk) can't mistake it for the end of the message.
func (d *Bdat) Read(b []byte) (int, error) {
	if d.err != nil {
		return 0, d.err
	}
	n, err := d.read(b)
	if err != nil && err != io.EOF { //nolint:errorlint // read returns io.EOF itself, unwrapped
		d.err = err
	}
	return n, err
}

// Err returns the sticky error of Read, nil if there was none (io.EOF isn't
// an error).
func (d *Bdat) Err() error {
	return d.err
}

func (d *Bdat) read(b []byte) (int, error) {
	for d.size == 0 { // the next chunk, an empty one (BDAT 0) is skipped
		if d.last {
			return 0, io.EOF
		}

		cmd, arg, err := d.nextCommand()
		if err != nil {
			if errors.Is(err, io.EOF) { // the connection ended in the middle of the message
				return 0, io.ErrUnexpectedEOF
			}
			return 0, err
		}

		switch cmd {
		case "BDAT":
			d.size, d.last, err = BdatArg(arg)
			if err != nil {
				return 0, d.skipChunk(err)
			}
		case "RSET":
			return 0, deltasmtp.ErrBDATReset
		case "QUIT":
			return 0, deltasmtp.ErrBDATQuit
		default:
			return 0, deltasmtp.ErrBDATExpected
		}
	}

	if d.maxMessageBytes > 0 && d.bytesReceived+d.size > d.maxMessageBytes {
		return 0, deltasmtp.ErrDataTooLarge
	}

	// Never read beyond the chunk, without an io.LimitReader per chunk.
	if int64(len(b)) > d.size {
		b = b[:d.size]
	}

	n, err := d.input.Read(b)
	d.bytesReceived += int64(n)
	d.size -= int64(n)

	if errors.Is(err, io.EOF) {
		if d.size == 0 && d.last {
			// The last chunk is complete, e.g. a TLS close_notify right after it.
			return n, nil
		}
		// The chunk isn't complete: the connection ended in the middle of the message.
		err = io.ErrUnexpectedEOF
	}

	return n, err
}

// Received returns the bytes of the message read so far, a skipped chunk
// (see skipChunk) isn't counted.
func (d *Bdat) Received() int64 {
	return d.bytesReceived
}

// skipChunk skips the chunk of a BDAT command rejected with err (see BdatArg)
// and returns err. The chunk is on the wire, read as commands it would put the
// connection out of sync. Like a chunk that is read, it counts for the maximum
// message size: a larger one isn't skipped.
func (d *Bdat) skipChunk(err error) error {
	size := d.size
	d.size = 0
	if d.maxMessageBytes > 0 && d.bytesReceived+size > d.maxMessageBytes {
		return deltasmtp.ErrDataTooLarge
	}
	if _, copyErr := io.CopyN(io.Discard, d.input, size); copyErr != nil {
		if errors.Is(copyErr, io.EOF) {
			return io.ErrUnexpectedEOF
		}
		return copyErr
	}
	return err
}
