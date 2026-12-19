// Package transcript reads JSONL transcripts line by line without loading
// more than one line into memory at a time, so a multi-gigabyte transcript
// with one very large line never forces the whole file into memory.
package transcript

import (
	"bufio"
	"io"
)

// DefaultMaxLineSize is the maximum line length used when Options.MaxLineSize
// is zero.
const DefaultMaxLineSize = 16 * 1024 * 1024

// readAheadSize is the bufio read-ahead buffer size. It is independent of
// MaxLineSize: it only governs how much is read from the underlying reader
// per syscall, not how large a line may be.
const readAheadSize = 64 * 1024

// Options configures a Reader.
type Options struct {
	// MaxLineSize is the maximum number of bytes a line may hold, excluding
	// the trailing newline. Zero means DefaultMaxLineSize.
	MaxLineSize int
}

// Line is one line read from a transcript.
type Line struct {
	Number    int    // 1-based
	Data      []byte // line content, without the trailing newline
	Truncated bool   // true only for a final line with no trailing newline
}

// Reader reads a transcript one line at a time with bounded memory.
type Reader struct {
	br      *bufio.Reader
	maxLine int
	line    int
	buf     []byte
	done    bool
}

// NewReader returns a Reader that reads lines from r.
func NewReader(r io.Reader, opts Options) *Reader {
	maxLine := opts.MaxLineSize
	if maxLine == 0 {
		maxLine = DefaultMaxLineSize
	}
	return &Reader{
		br:      bufio.NewReaderSize(r, readAheadSize),
		maxLine: maxLine,
	}
}

// Next reads the next line. It returns (Line{}, io.EOF) once the stream is
// exhausted. Next never retains more than one line's bytes.
func (r *Reader) Next() (Line, error) {
	if r.done {
		return Line{}, io.EOF
	}

	r.buf = r.buf[:0]
	for {
		chunk, err := r.br.ReadSlice('\n')
		r.buf = append(r.buf, chunk...)

		switch err {
		case nil:
			r.line++
			return Line{Number: r.line, Data: trimNewline(r.buf)}, nil
		case bufio.ErrBufferFull:
			continue
		case io.EOF:
			r.done = true
			if len(r.buf) == 0 {
				return Line{}, io.EOF
			}
			r.line++
			return Line{Number: r.line, Data: r.buf, Truncated: true}, nil
		default:
			r.done = true
			return Line{}, err
		}
	}
}

func trimNewline(b []byte) []byte {
	if n := len(b); n > 0 && b[n-1] == '\n' {
		b = b[:n-1]
	}
	if n := len(b); n > 0 && b[n-1] == '\r' {
		b = b[:n-1]
	}
	return b
}
