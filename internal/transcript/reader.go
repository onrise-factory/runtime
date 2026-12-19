// Package transcript reads JSONL transcripts line by line without loading
// more than one line into memory at a time, so a multi-gigabyte transcript
// with one very large line never forces the whole file into memory.
package transcript

import (
	"bufio"
	"encoding/json"
	"fmt"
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

// LineTooLongError reports that line Number exceeded the configured maximum
// and was discarded. The following call to Next continues with the next
// line.
type LineTooLongError struct {
	Number int
	Max    int
}

func (e *LineTooLongError) Error() string {
	return fmt.Sprintf("transcript: line %d exceeds maximum size of %d bytes", e.Number, e.Max)
}

// InvalidJSONError reports that line Number was not valid JSON. The line's
// bytes are still returned in the accompanying Line, and Next continues
// normally afterward.
type InvalidJSONError struct {
	Number int
	Err    error
}

func (e *InvalidJSONError) Error() string {
	return fmt.Sprintf("transcript: line %d is not valid JSON: %v", e.Number, e.Err)
}

func (e *InvalidJSONError) Unwrap() error {
	return e.Err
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
// exhausted. A line over the configured maximum is reported as a
// *LineTooLongError (Line is the zero value); reading continues with the
// next line on the following call. A line that is not valid JSON is
// reported as an *InvalidJSONError alongside its Line.Data, and reading
// continues normally. Next never retains more than one line's bytes.
func (r *Reader) Next() (Line, error) {
	if r.done {
		return Line{}, io.EOF
	}

	r.buf = r.buf[:0]
	overflow := false
	gotAny := false
	for {
		chunk, err := r.br.ReadSlice('\n')
		if len(chunk) > 0 {
			gotAny = true
		}
		if !overflow {
			if len(r.buf)+len(chunk) > r.maxLine {
				overflow = true
				r.buf = r.buf[:0]
			} else {
				r.buf = append(r.buf, chunk...)
			}
		}

		switch err {
		case nil:
			r.line++
			if overflow {
				return Line{}, &LineTooLongError{Number: r.line, Max: r.maxLine}
			}
			return r.finishLine(trimNewline(r.buf), false)
		case bufio.ErrBufferFull:
			continue
		case io.EOF:
			r.done = true
			if !gotAny {
				return Line{}, io.EOF
			}
			r.line++
			if overflow {
				return Line{}, &LineTooLongError{Number: r.line, Max: r.maxLine}
			}
			return r.finishLine(r.buf, true)
		default:
			r.done = true
			return Line{}, err
		}
	}
}

func (r *Reader) finishLine(data []byte, truncated bool) (Line, error) {
	if err := checkValidJSON(data); err != nil {
		return Line{Number: r.line, Data: data, Truncated: truncated}, &InvalidJSONError{Number: r.line, Err: err}
	}
	return Line{Number: r.line, Data: data, Truncated: truncated}, nil
}

func checkValidJSON(data []byte) error {
	var v any
	return json.Unmarshal(data, &v)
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
