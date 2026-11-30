// Copyright 2010 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Based on the modifications from
// https://github.com/go-textproto/textproto/blob/v0/writer.go

package smtpwriter

import (
	"bufio"
	"bytes"
	"io"
)

// NewDot returns a writer that dot-encodes a message to w (RFC 5321 section
// 4.5.2). It inserts leading dots when necessary and adds the final .\r\n line
// when it is closed. Lines have to end with \r\n: like Postfix
// (cleanup_replace_stray_cr_lf), a stray \r or \n, not part of a \r\n, is
// replaced with a space. A client must not send it (RFC 5321 section 2.3.8),
// and a receiver may take it as a line end, which would allow SMTP smuggling,
// e.g. with "\r.\r\n" or "\n.\r\n". The caller should close the writer before
// the next call to a method on w.
func NewDot(writer *bufio.Writer) io.WriteCloser {
	d := &Dot{}
	d.Reset(writer)
	return d
}

// Reset sets d up to write a new message like a Dot of NewDot. It lets a
// connection reuse its writer for every message.
func (d *Dot) Reset(writer *bufio.Writer) {
	*d = Dot{W: writer}
}

// Dot writes a dot-encoded message, see NewDot.
type Dot struct {
	W     *bufio.Writer
	state int
}

// dotcrlf is the end of data line.
var dotcrlf = []byte(".\r\n")

// lf is a line feed, for bytes.Count.
var lf = []byte("\n")

const (
	wstateBegin     = iota // starting state, beginning of the first line
	wstateBeginLine        // beginning of a line
	wstateCR               // the last write ended with \r, not written yet
	wstateData             // in the middle of a line
)

// Write writes b as part of the message, line by line.
func (d *Dot) Write(b []byte) (n int, err error) {
	bw := d.W
	for len(b) > 0 {
		if d.state == wstateCR {
			// The \r held back from the last write: a line end with its \n,
			// otherwise stray.
			if b[0] == '\n' {
				if _, err = bw.Write(crlf); err != nil {
					return n, err
				}
				d.state = wstateBeginLine
				b = b[1:]
				n++
				continue
			}
			if err = bw.WriteByte(' '); err != nil {
				return n, err
			}
			d.state = wstateData
		}

		// A leading dot is stuffed at the beginning of every line.
		if d.state != wstateData && b[0] == '.' {
			if err = bw.WriteByte('.'); err != nil {
				return n, err
			}
		}

		// The common case first: complete \r\n lines, written at once. At most
		// a buffer full: larger writes would bypass the buffer, written in one
		// piece the server can't read them while they are sent.
		if k := cleanLines(b[:min(len(b), bw.Size())]); k > 0 {
			if _, err = bw.Write(b[:k]); err != nil {
				return n, err
			}
			d.state = wstateBeginLine
			b = b[k:]
			n += k
			continue
		}

		// Otherwise a single line: the last one or one with a stray \r or \n.

		var consumed int
		switch end := lineEnd(b); {
		case end < 0: // the line goes on in the next write
			consumed, d.state = len(b), wstateData
			_, err = bw.Write(b)
		case b[end] == '\r' && end+1 == len(b): // see wstateCR
			consumed, d.state = len(b), wstateCR
			_, err = bw.Write(b[:end])
		case b[end] == '\r' && b[end+1] == '\n':
			consumed, d.state = end+2, wstateBeginLine
			_, err = bw.Write(b[:consumed])
		default: // a stray \n or \r, replaced with a space: the line goes on
			consumed, d.state = end+1, wstateData
			if _, err = bw.Write(b[:end]); err == nil {
				err = bw.WriteByte(' ')
			}
		}
		if err != nil {
			return n, err
		}
		b = b[consumed:]
		n += consumed
	}
	return n, nil
}

// cleanLines returns the length of the complete lines at the start of b that
// are written unchanged: each ends with \r\n, none has a stray \r or \n, and
// none but the first starts with a dot (it needs stuffing). 0 if the first line
// isn't such a line.
//
// Only the \r are searched line by line, the stray \n are ruled out for all
// lines at once: every \n has to be one of a \r\n.
func cleanLines(b []byte) int {
	end, lines := 0, 0
	for end < len(b) {
		cr := bytes.IndexByte(b[end:], '\r')
		if cr < 0 {
			break
		}
		cr += end
		if cr+1 == len(b) || b[cr+1] != '\n' { // at the end of b, or stray
			break
		}
		end, lines = cr+2, lines+1
		if end < len(b) && b[end] == '.' { // the next line needs stuffing
			break
		}
	}
	if end == 0 || bytes.Count(b[:end], lf) == lines {
		return end
	}
	// A stray \n (every \r found is part of a \r\n): the lines before the
	// first one with a stray \n.
	for i := 0; ; i++ {
		i += bytes.IndexByte(b[i:end], '\n')
		if i == 0 || b[i-1] != '\r' {
			if start := bytes.LastIndex(b[:i], crlf); start >= 0 {
				return start + 2
			}
			return 0
		}
	}
}

// lineEnd returns the index of the first \r or \n in b, -1 if there is none.
// bytes.IndexByte is much faster than bytes.IndexAny, so the \n is searched
// first and the \r only before it.
func lineEnd(b []byte) int {
	nl := bytes.IndexByte(b, '\n')
	beforeNL := b
	if nl >= 0 {
		beforeNL = b[:nl]
	}
	if cr := bytes.IndexByte(beforeNL, '\r'); cr >= 0 {
		return cr
	}
	return nl
}

// Close ends the message with the end of data line and flushes it. An
// unfinished line is ended, a \r held back at the end is stray.
func (d *Dot) Close() error {
	bw := d.W
	switch d.state {
	case wstateBeginLine:
	case wstateCR:
		if _, err := bw.WriteString(" \r\n"); err != nil {
			return err
		}
	default:
		if _, err := bw.Write(crlf); err != nil {
			return err
		}
	}
	if _, err := bw.Write(dotcrlf); err != nil {
		return err
	}
	return bw.Flush()
}
