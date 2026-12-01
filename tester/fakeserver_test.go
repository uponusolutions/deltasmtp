package tester_test

import (
	"bufio"
	"io"
	"net"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/uponusolutions/deltasmtp/tester"
)

// Without a BDAT handler the chunk is consumed, it isn't read as commands.
func TestFakeServerBdatConsumesChunk(t *testing.T) {
	f := &tester.FakeServer{Extensions: []string{"CHUNKING"}}
	c, err := net.Dial("tcp", f.Listen(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	r := bufio.NewReader(c)

	readLine := func() string {
		t.Helper()
		l, err := r.ReadString('\n')
		require.NoError(t, err)
		return l
	}
	require.Equal(t, "220 fake ESMTP\r\n", readLine())

	// The chunk looks like a command: answered, it would add a reply.
	_, err = io.WriteString(c, "BDAT 12 LAST\r\nNOOP\r\nNOOP\r\nRSET\r\n")
	require.NoError(t, err)
	require.Equal(t, "250 ok\r\n", readLine())
	require.Equal(t, "250 ok\r\n", readLine()) // RSET

	require.Equal(t, []string{"BDAT 12 LAST", "RSET"}, f.Commands())
}

// A BDAT line without a valid size closes the connection, the session would
// be out of sync.
func TestFakeServerBdatInvalidSize(t *testing.T) {
	f := &tester.FakeServer{}
	c, err := net.Dial("tcp", f.Listen(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	r := bufio.NewReader(c)

	_, err = r.ReadString('\n')
	require.NoError(t, err)
	_, err = io.WriteString(c, "BDAT x LAST\r\n")
	require.NoError(t, err)
	_, err = r.ReadString('\n')
	require.ErrorIs(t, err, io.EOF)
}
