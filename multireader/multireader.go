// Package multireader concatenates readers like io.MultiReader, but the result
// keeps Len and WriteTo of its parts. A message reader with Len is announced
// with SIZE by the mailer, WriteTo writes every part at once.
//
// Copied from golang/go and modified, see multiReader.
package multireader

import (
	"bytes"
	"errors"
	"io"
)

// Reader extends io.Reader with Len and WriteTo.
type Reader interface {
	io.Reader
	io.WriterTo
	Len() int
}

// Modified from https://github.com/golang/go/blob/master/src/io/multi.go
type multiReader struct {
	readers []Reader
}

type eofReader struct{}

func (eofReader) Read([]byte) (int, error) {
	return 0, io.EOF
}

func (eofReader) Len() int {
	return 0
}

func (eofReader) WriteTo(_ io.Writer) (sum int64, err error) {
	return 0, nil
}

func (mr *multiReader) Read(p []byte) (n int, err error) {
	for len(mr.readers) > 0 {
		// Optimization to flatten nested multiReaders (Issue 13558).
		if len(mr.readers) == 1 {
			if r, ok := mr.readers[0].(*multiReader); ok {
				mr.readers = r.readers
				continue
			}
		}
		n, err = mr.readers[0].Read(p)
		if errors.Is(err, io.EOF) {
			// Use eofReader instead of nil to avoid nil panic
			// after performing flatten (Issue 18232).
			mr.readers[0] = eofReader{} // permit earlier GC
			mr.readers = mr.readers[1:]
		}
		if n > 0 || !errors.Is(err, io.EOF) {
			if errors.Is(err, io.EOF) && len(mr.readers) > 0 {
				// Don't return EOF yet. More readers remain.
				err = nil
			}
			return n, err
		}
	}
	return 0, io.EOF
}

func (mr *multiReader) WriteTo(w io.Writer) (sum int64, err error) {
	n := int64(0)
	for _, r := range mr.readers {
		rn, err := r.WriteTo(w)
		n += rn
		if err != nil {
			return n, err
		}
	}
	return n, nil
}

func (mr *multiReader) Len() int {
	length := 0
	for _, r := range mr.readers {
		length += r.Len()
	}
	return length
}

// Builder collects readers to concatenate.
type Builder struct {
	readers []Reader
}

// AddReader adds the next readers.
// The Reader of the builder takes ownership of them.
func (mrf *Builder) AddReader(readers ...Reader) {
	mrf.readers = append(mrf.readers, readers...)
}

// AddBytes adds the byte slices as the next readers.
// The Reader of the builder takes ownership of them.
func (mrf *Builder) AddBytes(arrbytes ...[]byte) {
	for _, reader := range arrbytes {
		mrf.readers = append(mrf.readers, bytes.NewBuffer(reader))
	}
}

// Reader returns the concatenation of all added readers and empties the builder.
func (mrf *Builder) Reader() Reader {
	if len(mrf.readers) == 0 {
		return eofReader{}
	}

	var reader Reader

	if len(mrf.readers) == 1 {
		reader = mrf.readers[0]
	} else {
		reader = New(mrf.readers...)
	}

	// reset state
	mrf.readers = nil

	return reader
}

// New returns a Reader that's the logical concatenation of
// the provided input readers. They're read sequentially. Once all
// inputs have returned EOF, Read will return EOF.  If any of the readers
// return a non-nil, non-EOF error, Read will return that error.
// The new Reader takes ownership of the readers.
func New(readers ...Reader) Reader {
	return &multiReader{readers}
}
