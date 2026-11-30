package smtpreader

import (
	"bufio"
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/uponusolutions/deltasmtp"
)

// firstBdat reads the first BDAT command of input and returns the remaining
// input and the parsed arguments of the command.
func firstBdat(t *testing.T, input string) (in *bufio.Reader, size int64, last bool) {
	t.Helper()
	in = bufio.NewReader(strings.NewReader(input))
	line, prefix, err := in.ReadLine()
	require.NoError(t, err)
	require.False(t, prefix)
	size, last, err = BdatArg(string(line[5:]))
	require.NoError(t, err)
	return in, size, last
}

// nextBdat returns a nextCommand function reading the following commands from in.
func nextBdat(t *testing.T, in *bufio.Reader) func() (string, string, error) {
	return func() (string, string, error) {
		line, prefix, err := in.ReadLine()
		require.NoError(t, err)
		require.False(t, prefix)
		return string(line[0:4]), string(line[5:]), nil
	}
}

func TestBdatReaderArgErrors(t *testing.T) {
	t.Run("NoArguments", func(t *testing.T) {
		_, _, err := BdatArg("")
		require.ErrorContains(t, err, "501")
	})

	t.Run("TooManyArguments", func(t *testing.T) {
		_, _, err := BdatArg("5 b c")
		require.ErrorContains(t, err, "501")
	})

	t.Run("InvalidArguments", func(t *testing.T) {
		_, _, err := BdatArg("5 FIRST")
		require.ErrorContains(t, err, "501")

		_, _, err = BdatArg("-1")
		require.ErrorContains(t, err, "501")
	})

	t.Run("InvalidArgAtStart", func(t *testing.T) {
		_, _, _ = firstBdat(t, "BDAT 3\r\nhapBDAT 0 LAST\r\n")
		_, _, err := BdatArg("4 FIRST")
		require.ErrorContains(t, err, "501")
	})

	t.Run("InvalidArgNextCommand", func(t *testing.T) {
		in, size, last := firstBdat(t, "BDAT 3\r\nhapBDAT 0 LAST\r\n")
		_, err := io.ReadAll(NewBdat(size, last, 0, in, func() (string, string, error) {
			return "BDAT", "4 FIRST", nil
		}))
		require.ErrorContains(t, err, "501")

		_, err = io.ReadAll(NewBdat(size, last, 0, in, func() (string, string, error) {
			return "STRANGE", "4 LAST", nil
		}))
		// another command than BDAT, e.g. DATA: 503 (RFC 3030 section 2)
		require.ErrorContains(t, err, "503")
	})
}

func TestBdatReader(t *testing.T) {
	t.Run("LastWithoutData", func(t *testing.T) {
		in, size, last := firstBdat(t, "BDAT 3\r\nhapBDAT 0 LAST\r\n")
		res, err := io.ReadAll(NewBdat(size, last, 0, in, nextBdat(t, in)))
		require.NoError(t, err)
		require.Equal(t, "hap", string(res))
	})

	t.Run("NoChunkingLimit", func(t *testing.T) {
		in, size, last := firstBdat(t, "BDAT 3\r\nhapBDAT 2 LAST\r\npy")
		res, err := io.ReadAll(NewBdat(size, last, 0, in, nextBdat(t, in)))
		require.NoError(t, err)
		require.Equal(t, "happy", string(res))
	})

	t.Run("MaxMessageSizeExceeded", func(t *testing.T) {
		in, size, last := firstBdat(t, "BDAT 3\r\nhapBDAT 2 LAST\r\npy")
		_, err := io.ReadAll(NewBdat(size, last, 4, in, nextBdat(t, in)))
		require.ErrorIs(t, err, deltasmtp.ErrDataTooLarge)
	})

	t.Run("ToFewBytes", func(t *testing.T) {
		in, size, last := firstBdat(t, "BDAT 3\r\nhapBDAT 2 LAST\r\np")
		_, err := io.ReadAll(NewBdat(size, last, 6, in, nextBdat(t, in)))
		require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	})

	t.Run("NextCommandErrorEOF", func(t *testing.T) {
		in, size, last := firstBdat(t, "BDAT 3\r\nhapBDAT 2 LAST\r\npy")
		_, err := io.ReadAll(NewBdat(size, last, 4, in, func() (string, string, error) {
			return "", "", io.EOF
		}))
		require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	})

	t.Run("NextCommandErrorRandomSmtpError", func(t *testing.T) {
		in, size, last := firstBdat(t, "BDAT 3\r\nhapBDAT 2 LAST\r\npy")
		_, err := io.ReadAll(NewBdat(size, last, 4, in, func() (string, string, error) {
			return "", "", deltasmtp.ErrAuthFailed
		}))
		require.ErrorIs(t, err, deltasmtp.ErrAuthFailed)
	})
}

// The server relies on the limit error being sticky to detect a breach the
// backend swallowed: every further Read must fail without consuming input.
func TestBdatReaderLimitSticky(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input string
		read  string
		rest  string
	}{
		{name: "FirstChunk", input: "BDAT 5 LAST\r\nhappyNOOP\r\n", read: "", rest: "happyNOOP\r\n"},
		{name: "SecondChunk", input: "BDAT 3\r\nhapBDAT 2 LAST\r\npyNOOP\r\n", read: "hap", rest: "pyNOOP\r\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			readerInput, size, last := firstBdat(t, tc.input)
			reader := NewBdat(size, last, 4, readerInput, func() (string, string, error) {
				line, _, err := readerInput.ReadLine()
				if err != nil {
					return "", "", err
				}
				return string(line[0:4]), string(line[5:]), nil
			})

			res, err := io.ReadAll(reader)
			require.ErrorIs(t, err, deltasmtp.ErrDataTooLarge)
			require.Equal(t, tc.read, string(res))

			for range 3 {
				n, err := reader.Read(make([]byte, 10))
				require.Zero(t, n)
				require.ErrorIs(t, err, deltasmtp.ErrDataTooLarge)
			}

			// the chunk is still pending on the input
			rest, err := io.ReadAll(readerInput)
			require.NoError(t, err)
			require.Equal(t, tc.rest, string(rest))
		})
	}
}

// An error is sticky: a backend reading on after a malformed BDAT command, an
// RSET or a QUIT must not get io.EOF, a truncated message isn't complete.
func TestBdatReaderErrorSticky(t *testing.T) {
	for _, tc := range []struct {
		name    string
		cmd     string
		arg     string
		wantErr error
	}{
		{name: "MalformedSize", cmd: "BDAT", arg: "x", wantErr: deltasmtp.ErrBDATMalformedSize},
		{name: "UnknownArg", cmd: "BDAT", arg: "0 FIRST", wantErr: deltasmtp.ErrBDATUnknownArg},
		{name: "Reset", cmd: "RSET", wantErr: deltasmtp.ErrBDATReset},
		{name: "Quit", cmd: "QUIT", wantErr: deltasmtp.ErrBDATQuit},
		{name: "Unexpected", cmd: "NOOP", wantErr: deltasmtp.ErrBDATExpected},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in, size, last := firstBdat(t, "BDAT 3\r\nhap")
			calls := 0
			r := NewBdat(size, last, 0, in, func() (string, string, error) {
				calls++
				return tc.cmd, tc.arg, nil
			})

			res, err := io.ReadAll(r)
			require.ErrorIs(t, err, tc.wantErr)
			require.Equal(t, "hap", string(res))

			for range 2 {
				n, err := r.Read(make([]byte, 8))
				require.Zero(t, n)
				require.ErrorIs(t, err, tc.wantErr)
			}
			require.Equal(t, 1, calls, "no command is read after the error")
		})
	}
}

// RFC 3030 section 2: chunk-size = 1*DIGIT, an empty chunk without LAST is
// valid and skipped.
func TestBdatReaderEmptyChunk(t *testing.T) {
	in, size, last := firstBdat(t, "BDAT 3\r\nabcBDAT 0\r\nBDAT 2 LAST\r\nde")
	res, err := io.ReadAll(NewBdat(size, last, 0, in, nextBdat(t, in)))
	require.NoError(t, err)
	require.Equal(t, "abcde", string(res))

	size, last, err = BdatArg("0")
	require.NoError(t, err)
	require.Zero(t, size)
	require.False(t, last)
}

// eofReader returns its data together with io.EOF, like a bufio.Reader passing
// through a large read or a tls.Conn with a close_notify after the data.
type eofReader struct{ data string }

func (r *eofReader) Read(b []byte) (int, error) {
	n := copy(b, r.data)
	r.data = r.data[n:]
	if r.data == "" {
		return n, io.EOF
	}
	return n, nil
}

// The last chunk is complete although the input ends with it.
func TestBdatReaderEOFWithLastChunk(t *testing.T) {
	r := NewBdat(5, true, 0, &eofReader{data: "12345"}, nil)
	res, err := io.ReadAll(r)
	require.NoError(t, err)
	require.Equal(t, "12345", string(res))

	// A chunk that isn't the last one is incomplete at the end of the input.
	r = NewBdat(5, false, 0, &eofReader{data: "12345"}, func() (string, string, error) {
		return "", "", io.EOF
	})
	_, err = io.ReadAll(r)
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
}

// A chunk size over 32 bits is valid (RFC 3030 sets no maximum).
func TestBdatArgLargeSize(t *testing.T) {
	size, last, err := BdatArg("5000000000 LAST")
	require.NoError(t, err)
	require.True(t, last)
	require.Equal(t, int64(5000000000), size)

	// The size of a rejected command is returned, its chunk has to be skipped.
	size, _, err = BdatArg("6 LAST X")
	require.ErrorIs(t, err, deltasmtp.ErrBDATTooManyArgs)
	require.Equal(t, int64(6), size)

	// A size that can't be parsed leaves the connection out of sync.
	_, _, err = BdatArg("6x")
	require.ErrorAs(t, err, new(OutOfSyncError))
	require.ErrorIs(t, err, deltasmtp.ErrBDATMalformedSize)
	require.False(t, deltasmtp.IsStatusError(err), "not a rejection the session survives")
}
