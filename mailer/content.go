package mailer

import (
	"errors"
	"fmt"
	"io"
	"sync"
)

// content is a message opened for a transaction: data or str, or r if it isn't nil.
type content struct {
	r    io.Reader
	data []byte
	str  string
}

// open opens msg for a transaction.
func open[M Message](msg M) (content, error) {
	switch m := any(msg).(type) {
	case string:
		return content{str: m}, nil
	case []byte:
		return content{data: m}, nil
	case func() io.Reader:
		if r := m(); r != nil {
			return content{r: r}, nil
		}
	case func() (io.ReadCloser, error):
		r, err := m()
		if err != nil {
			return content{}, fmt.Errorf("mailer: open message: %w", err)
		}
		if r != nil {
			return content{r: r}, nil
		}
	default:
		panic("unreachable")
	}
	// Without the check it would be sent as an empty message.
	return content{}, errNilReader
}

// errNilReader is returned for a message function returning a nil reader.
var errNilReader = errors.New("mailer: the message function returned a nil reader")

// size returns the size of the message, 0 if unknown.
func (m content) size() int64 {
	if m.r == nil {
		return int64(len(m.data) + len(m.str))
	}
	if l, ok := m.r.(interface{ Len() int }); ok {
		return int64(l.Len())
	}
	return 0
}

// close closes the reader if it is an io.Closer.
func (m content) close() {
	if closer, ok := m.r.(io.Closer); ok {
		_ = closer.Close()
	}
}

// writeTo writes the message to w and returns the bytes written.
func (m content) writeTo(w io.Writer) (int64, error) {
	if m.data != nil {
		n, err := w.Write(m.data)
		return int64(n), err
	}

	if m.r != nil {
		return io.Copy(w, m.r) // the content implements io.ReaderFrom, no buffer is allocated
	}

	// []byte(m.str), also by io.WriteString, would copy the whole message.
	buf := getCopyBuffer()
	defer copyBuffers.Put(buf)
	var written int64
	for s := m.str; len(s) > 0; {
		n := copy(*buf, s)
		k, err := w.Write((*buf)[:n])
		written += int64(k)
		if err != nil {
			return written, err
		}
		s = s[n:]
	}
	return written, nil
}

// copyBuffers holds the buffers to write a string message without copying it at once.
var copyBuffers sync.Pool

func getCopyBuffer() *[]byte {
	if b, ok := copyBuffers.Get().(*[]byte); ok {
		return b
	}
	b := make([]byte, 32*1024)
	return &b
}
