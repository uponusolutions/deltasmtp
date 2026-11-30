// Copyright 2010 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package smtpwriter_test

import (
	"bufio"
	"bytes"
	"io"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/uponusolutions/deltasmtp/internal/smtpwriter"
)

// writeChunks writes each chunk to w and requires it to be fully written.
func writeChunks(t *testing.T, w io.Writer, chunks ...string) {
	t.Helper()
	for _, c := range chunks {
		n, err := w.Write([]byte(c))
		require.NoError(t, err)
		require.Equal(t, len(c), n)
	}
}

func TestDotWriter(t *testing.T) {
	const encoded = "abc\r\n..def\r\n...ghi\r\n..jkl\r\n..\r\n.\r\n"
	for _, tc := range []struct {
		name   string
		chunks []string
		want   string
	}{
		{"Encode", []string{"abc\r\n.def\r\n..ghi\r\n.jkl\r\n."}, encoded},
		// a \r\n split between two writes is still a line end
		{"EncodeSeparateWrites", []string{"abc\r", "\n.def\r\n..ghi\r\n.jkl\r\n."}, encoded},
		{"Empty", nil, "\r\n.\r\n"},
		{"UnfinishedLine", []string{"abc"}, "abc\r\n.\r\n"},
		// Like Postfix (cleanup_replace_stray_cr_lf): a stray \r or \n is a space,
		// the line goes on and a dot after it isn't at a line start.
		{"BareLF", []string{"abc\n.def\r\n"}, "abc .def\r\n.\r\n"},
		{"BareCR", []string{"a\rb\r\n"}, "a b\r\n.\r\n"},
		{"BareCRAtEndOfWrite", []string{"abc\r", ".def\r\n"}, "abc .def\r\n.\r\n"},
		{"BareCRAtEnd", []string{"abc\r"}, "abc \r\n.\r\n"},
		{"LFCR", []string{"a\n\rb\r\n"}, "a  b\r\n.\r\n"},
		// SMTP smuggling: no end of data line, whatever the variant
		{
			"SmugglingBareCR",
			[]string{"Subject: x\r\n\r\nfoo\r.\r\nMAIL FROM:<evil@x>\r\n"},
			"Subject: x\r\n\r\nfoo .\r\nMAIL FROM:<evil@x>\r\n.\r\n",
		},
		{"SmugglingBareCRSplit", []string{"foo\r", ".\r\nbar"}, "foo .\r\nbar\r\n.\r\n"},
		{"SmugglingBareLF", []string{"foo\n.\r\nbar"}, "foo .\r\nbar\r\n.\r\n"},
		{"SmugglingBareLFOnly", []string{"foo\n.\nbar"}, "foo . bar\r\n.\r\n"},
		// a \r held back, then a stray one: the first is stray, the second ends the line
		{"CRCRLFSplit", []string{"a\r", "\r\nb"}, "a \r\nb\r\n.\r\n"},
		{"CRSplitBeforeDot", []string{"a\r", "\n", ".b\r\n"}, "a\r\n..b\r\n.\r\n"},
		{"DotLineInMiddle", []string{"a\r\n.\r\nb\r\n"}, "a\r\n..\r\nb\r\n.\r\n"},
		{"EmptyLines", []string{"\r\n\r\n.\r\n\r\n"}, "\r\n\r\n..\r\n\r\n.\r\n"},
		{"OnlyStray", []string{"\n\r\n\r"}, " \r\n \r\n.\r\n"},
		{"DotAfterStrayAtLineStart", []string{"\n.a\r\n"}, " .a\r\n.\r\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			d := smtpwriter.NewDot(bufio.NewWriter(&buf))
			writeChunks(t, d, tc.chunks...)
			require.NoError(t, d.Close())
			require.Equal(t, tc.want, buf.String())
		})
	}
}

// TestDotWriterLeadingDot checks that a dot at the very beginning of the
// first line is stuffed, as required by RFC 5321 4.5.2 (transparency).
// Without stuffing the first line, a body starting with a dot is silently
// corrupted (or misread as end-of-data) by a conforming receiver.
func TestDotWriterLeadingDot(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{".hello\r\n", "..hello\r\n.\r\n"},
		{".\r\nfoo\r\n", "..\r\nfoo\r\n.\r\n"},
		{"..x\r\n", "...x\r\n.\r\n"},
	} {
		var buf bytes.Buffer
		d := smtpwriter.NewDot(bufio.NewWriter(&buf))
		writeChunks(t, d, tc.in)
		require.NoError(t, d.Close())
		require.Equal(t, tc.want, buf.String(), "input %q", tc.in)
	}
}

func TestDotWriterCloseEmptyWrite(t *testing.T) {
	var buf bytes.Buffer
	d := smtpwriter.NewDot(bufio.NewWriter(&buf))
	writeChunks(t, d, "")
	require.NoError(t, d.Close())
	require.Equal(t, "\r\n.\r\n", buf.String())
}

func TestDotWriterCloseNoWrite(t *testing.T) {
	var buf bytes.Buffer
	d := smtpwriter.NewDot(bufio.NewWriter(&buf))
	require.NoError(t, d.Close())
	require.Equal(t, "\r\n.\r\n", buf.String())
}
