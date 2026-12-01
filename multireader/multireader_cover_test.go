package multireader_test

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/uponusolutions/deltasmtp/multireader"
)

var errPart = errors.New("part failed")

// failingReader is a part that returns data and then errPart on Read and WriteTo.
type failingReader struct{ data string }

func (r *failingReader) Read(p []byte) (int, error) {
	n := copy(p, r.data)
	r.data = r.data[n:]
	if r.data == "" {
		return n, errPart
	}
	return n, nil
}

func (r *failingReader) WriteTo(w io.Writer) (int64, error) {
	n, _ := io.WriteString(w, r.data)
	r.data = r.data[n:]
	return int64(n), errPart
}

func (r *failingReader) Len() int { return len(r.data) }

// failingWriter accepts limit bytes, then fails.
type failingWriter struct {
	buf   bytes.Buffer
	limit int
}

func (w *failingWriter) Write(p []byte) (int, error) {
	if len(p) > w.limit-w.buf.Len() {
		n, _ := w.buf.Write(p[:w.limit-w.buf.Len()])
		return n, io.ErrShortWrite
	}
	return w.buf.Write(p)
}

// An empty Builder returns an empty reader: no data, Len 0, WriteTo writes nothing.
func TestBuilderEmpty(t *testing.T) {
	var b multireader.Builder
	r := b.Reader()
	assert.Equal(t, 0, r.Len())

	n, err := r.Read(make([]byte, 4))
	assert.Equal(t, 0, n)
	assert.Equal(t, io.EOF, err)

	var sink bytes.Buffer
	wn, err := r.WriteTo(&sink)
	require.NoError(t, err)
	assert.Zero(t, wn)
	assert.Empty(t, sink.String())
}

// A Builder with a single reader returns that reader itself, without a wrapper.
func TestBuilderSingle(t *testing.T) {
	var b multireader.Builder
	part := bytes.NewBufferString("only")
	b.AddReader(part)
	assert.Same(t, part, b.Reader())
}

// AddReader and AddBytes concatenate in order, Reader empties the builder.
func TestBuilderConcatAndReset(t *testing.T) {
	var b multireader.Builder
	b.AddBytes([]byte("Subject: x\r\n"), []byte("\r\n"))
	b.AddReader(strings.NewReader("body"), bytes.NewBufferString("\r\n"))

	r := b.Reader()
	assert.Equal(t, 20, r.Len())
	data, err := io.ReadAll(r)
	require.NoError(t, err)
	assert.Equal(t, "Subject: x\r\n\r\nbody\r\n", string(data))
	assert.Equal(t, 0, r.Len())

	// The builder starts over empty.
	assert.Equal(t, 0, b.Reader().Len())
	b.AddBytes([]byte("next"))
	data, err = io.ReadAll(b.Reader())
	require.NoError(t, err)
	assert.Equal(t, "next", string(data))
}

// Empty parts, also leading, trailing and nested ones, are skipped and add nothing to Len.
func TestEmptyParts(t *testing.T) {
	r := multireader.New(
		strings.NewReader(""),
		strings.NewReader("a"),
		multireader.New(),
		multireader.New(strings.NewReader(""), strings.NewReader("b")),
		bytes.NewBuffer(nil),
	)
	assert.Equal(t, 2, r.Len())
	require.NoError(t, iotest.TestReader(r, []byte("ab")))

	assert.Equal(t, 0, multireader.New().Len())
	n, err := multireader.New().Read(make([]byte, 1))
	assert.Equal(t, 0, n)
	assert.Equal(t, io.EOF, err)
}

// Reads of every size cross the part boundaries correctly (iotest checks
// one-byte, half and data-error reads), Len shrinks with every read.
func TestReadAcrossParts(t *testing.T) {
	newReader := func() multireader.Reader {
		return multireader.New(strings.NewReader("hel"), bytes.NewBufferString("lo "),
			multireader.New(strings.NewReader("wor"), strings.NewReader("ld")))
	}
	require.NoError(t, iotest.TestReader(newReader(), []byte("hello world")))

	for size := 1; size <= 12; size++ {
		r := newReader()
		var got []byte
		buf := make([]byte, size)
		for {
			assert.Equal(t, 11-len(got), r.Len(), "size %d", size)
			n, err := r.Read(buf)
			assert.LessOrEqual(t, n, size)
			got = append(got, buf[:n]...)
			if errors.Is(err, io.EOF) {
				break
			}
			require.NoError(t, err)
		}
		assert.Equal(t, "hello world", string(got), "size %d", size)
		assert.Equal(t, 0, r.Len())
	}
}

// A zero-length Read returns no data and no error while data remains.
func TestReadEmptyBuffer(t *testing.T) {
	r := multireader.New(strings.NewReader("a"))
	n, err := r.Read(nil)
	assert.Equal(t, 0, n)
	require.NoError(t, err)
	assert.Equal(t, 1, r.Len())
}

// WriteTo after a partial Read writes only the rest, a second WriteTo writes nothing.
func TestWriteToAfterRead(t *testing.T) {
	r := multireader.New(strings.NewReader("foo "), bytes.NewBufferString("bar"))
	buf := make([]byte, 2)
	_, err := io.ReadFull(r, buf)
	require.NoError(t, err)

	var sink bytes.Buffer
	n, err := r.WriteTo(&sink)
	require.NoError(t, err)
	assert.Equal(t, int64(5), n)
	assert.Equal(t, "o bar", sink.String())
	assert.Equal(t, 0, r.Len())

	n, err = r.WriteTo(&sink)
	require.NoError(t, err)
	assert.Zero(t, n)
}

// A non-EOF error of a part is returned by Read with its data, the parts after
// it aren't read.
func TestReadPartError(t *testing.T) {
	r := multireader.New(strings.NewReader("a"), &failingReader{data: "bc"}, strings.NewReader("d"))
	data, err := io.ReadAll(r)
	require.ErrorIs(t, err, errPart)
	assert.Equal(t, "abc", string(data))
}

// WriteTo stops at the first failing part and returns the bytes written so far.
func TestWriteToPartError(t *testing.T) {
	r := multireader.New(strings.NewReader("a"), &failingReader{data: "bc"}, strings.NewReader("d"))
	var sink bytes.Buffer
	n, err := r.WriteTo(&sink)
	require.ErrorIs(t, err, errPart)
	assert.Equal(t, int64(3), n)
	assert.Equal(t, "abc", sink.String())
	assert.Equal(t, 1, r.Len(), "the part after the error is left")
}

// A failing writer stops WriteTo with its error and the count of the written bytes.
func TestWriteToWriterError(t *testing.T) {
	r := multireader.New(strings.NewReader("foo"), strings.NewReader("bar"))
	w := &failingWriter{limit: 4}
	n, err := r.WriteTo(w)
	require.ErrorIs(t, err, io.ErrShortWrite)
	assert.Equal(t, int64(4), n)
	assert.Equal(t, "foob", w.buf.String())
}

// dataEOFReader returns io.EOF together with the last data, as io.Reader allows.
type dataEOFReader struct{ *strings.Reader }

func (r dataEOFReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if err == nil && r.Len() == 0 {
		err = io.EOF
	}
	return n, err
}

// A part returning io.EOF with its last data doesn't end the reader early, only
// the last part's io.EOF is passed on.
func TestReadDataWithEOF(t *testing.T) {
	r := multireader.New(dataEOFReader{strings.NewReader("ab")}, dataEOFReader{strings.NewReader("c")})
	buf := make([]byte, 4)
	n, err := r.Read(buf)
	require.NoError(t, err)
	assert.Equal(t, "ab", string(buf[:n]))

	n, err = r.Read(buf)
	assert.Equal(t, "c", string(buf[:n]))
	assert.Equal(t, io.EOF, err)
}
