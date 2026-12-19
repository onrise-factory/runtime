// Package transcript reads JSONL transcripts line by line without loading
// more than one line into memory at a time, so a multi-gigabyte transcript
// with one very large line never forces the whole file into memory.
package transcript

import (
	"bufio"
	"encoding/json"
	"errors"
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
		// MaxLineSize excludes the trailing newline, so only the final
		// chunk of a line (the one ReadSlice found '\n' in) should have
		// its newline bytes excluded from the count; an intermediate,
		// buffer-full chunk never contains one.
		contentLen := len(chunk)
		if err == nil {
			contentLen -= trailingNewlineLen(chunk)
		}
		if !overflow {
			if len(r.buf)+contentLen > r.maxLine {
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

// errNotValidJSON is returned by checkValidJSON for an invalid line.
var errNotValidJSON = errors.New("transcript: not valid JSON")

// checkValidJSON reports whether data is valid JSON without decoding it
// into a Go value: json.Valid only scans the bytes, so unlike
// json.Unmarshal its cost and allocation count do not grow with the
// number of elements in an array or object on the line.
func checkValidJSON(data []byte) error {
	if json.Valid(data) {
		return nil
	}
	return errNotValidJSON
}

// trailingNewlineLen returns the number of bytes at the end of b that make
// up its line terminator: 2 for "\r\n", 1 for "\n", 0 otherwise.
func trailingNewlineLen(b []byte) int {
	n := len(b)
	if n == 0 || b[n-1] != '\n' {
		return 0
	}
	if n >= 2 && b[n-2] == '\r' {
		return 2
	}
	return 1
}

func trimNewline(b []byte) []byte {
	return b[:len(b)-trailingNewlineLen(b)]
}
