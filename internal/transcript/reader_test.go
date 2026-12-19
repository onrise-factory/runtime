package transcript

import (
	"errors"
	"io"
	"strings"
	"testing"
)

func TestReader_Next_ReturnsLinesInOrder(t *testing.T) {
	input := `{"a":1}` + "\n" + `{"b":2}` + "\n" + `{"c":3}` + "\n"
	r := NewReader(strings.NewReader(input), Options{})

	want := []string{`{"a":1}`, `{"b":2}`, `{"c":3}`}
	for i, w := range want {
		line, err := r.Next()
		if err != nil {
			t.Fatalf("Next() #%d: unexpected error: %v", i+1, err)
		}
		if line.Number != i+1 {
			t.Errorf("Next() #%d: Number = %d, want %d", i+1, line.Number, i+1)
		}
		if string(line.Data) != w {
			t.Errorf("Next() #%d: Data = %q, want %q", i+1, line.Data, w)
		}
	}
}

func TestReader_Next_EOFAtEnd(t *testing.T) {
	r := NewReader(strings.NewReader(`{"a":1}`+"\n"), Options{})

	if _, err := r.Next(); err != nil {
		t.Fatalf("Next() #1: unexpected error: %v", err)
	}
	if _, err := r.Next(); err != io.EOF {
		t.Fatalf("Next() #2: err = %v, want io.EOF", err)
	}
}

func TestReader_Next_EmptyInput_ReturnsEOFImmediately(t *testing.T) {
	r := NewReader(strings.NewReader(""), Options{})

	if _, err := r.Next(); err != io.EOF {
		t.Fatalf("Next() err = %v, want io.EOF", err)
	}
}

func TestReader_Next_LineTooLong_ReturnsTypedErrorAndContinuesWithNextLine(t *testing.T) {
	long := strings.Repeat("a", 20)
	input := long + "\n" + `{"ok":true}` + "\n"
	r := NewReader(strings.NewReader(input), Options{MaxLineSize: 15})

	_, err := r.Next()
	var tooLong *LineTooLongError
	if !errors.As(err, &tooLong) {
		t.Fatalf("Next() #1: err = %v, want *LineTooLongError", err)
	}
	if tooLong.Number != 1 {
		t.Errorf("LineTooLongError.Number = %d, want 1", tooLong.Number)
	}
	if tooLong.Max != 15 {
		t.Errorf("LineTooLongError.Max = %d, want 15", tooLong.Max)
	}

	line, err := r.Next()
	if err != nil {
		t.Fatalf("Next() #2: unexpected error: %v", err)
	}
	if string(line.Data) != `{"ok":true}` {
		t.Errorf("Next() #2: Data = %q, want %q", line.Data, `{"ok":true}`)
	}
}

func TestReader_Next_InvalidJSON_ReturnsErrorWithLineNumber_AndKeepsReading(t *testing.T) {
	input := `not json` + "\n" + `{"ok":true}` + "\n"
	r := NewReader(strings.NewReader(input), Options{})

	_, err := r.Next()
	var invalid *InvalidJSONError
	if !errors.As(err, &invalid) {
		t.Fatalf("Next() #1: err = %v, want *InvalidJSONError", err)
	}
	if invalid.Number != 1 {
		t.Errorf("InvalidJSONError.Number = %d, want 1", invalid.Number)
	}
	if invalid.Unwrap() == nil {
		t.Errorf("InvalidJSONError.Unwrap() = nil, want non-nil")
	}

	line, err := r.Next()
	if err != nil {
		t.Fatalf("Next() #2: unexpected error: %v", err)
	}
	if string(line.Data) != `{"ok":true}` {
		t.Errorf("Next() #2: Data = %q, want %q", line.Data, `{"ok":true}`)
	}
}

func TestReader_Next_LastLineNoNewline_ReturnsTruncatedFlag(t *testing.T) {
	input := `{"a":1}` + "\n" + `{"b":2}`
	r := NewReader(strings.NewReader(input), Options{})

	if _, err := r.Next(); err != nil {
		t.Fatalf("Next() #1: unexpected error: %v", err)
	}

	line, err := r.Next()
	if err != nil {
		t.Fatalf("Next() #2: unexpected error: %v", err)
	}
	if !line.Truncated {
		t.Errorf("Next() #2: Truncated = false, want true")
	}
	if string(line.Data) != `{"b":2}` {
		t.Errorf("Next() #2: Data = %q, want %q", line.Data, `{"b":2}`)
	}

	if _, err := r.Next(); err != io.EOF {
		t.Fatalf("Next() #3: err = %v, want io.EOF", err)
	}
}

func TestReader_Next_MaxLineSizeOption_Honored(t *testing.T) {
	input := strings.Repeat("a", 5) + "\n"
	r := NewReader(strings.NewReader(input), Options{MaxLineSize: 3})

	_, err := r.Next()
	var tooLong *LineTooLongError
	if !errors.As(err, &tooLong) {
		t.Fatalf("Next() err = %v, want *LineTooLongError", err)
	}
	if tooLong.Max != 3 {
		t.Errorf("LineTooLongError.Max = %d, want 3", tooLong.Max)
	}
}

func TestReader_Next_LineAtExactMaxLineSize_NotRejected(t *testing.T) {
	// A JSON string "aaaaaaaaaa" (10 a's plus 2 quotes) is 12 valid-JSON
	// bytes, exactly MaxLineSize; it must not be rejected as too long.
	const maxSize = 12
	content := `"` + strings.Repeat("a", maxSize-2) + `"`
	r := NewReader(strings.NewReader(content+"\n"), Options{MaxLineSize: maxSize})

	line, err := r.Next()
	if err != nil {
		t.Fatalf("Next(): unexpected error: %v (a line of exactly MaxLineSize content bytes must not be rejected)", err)
	}
	if string(line.Data) != content {
		t.Errorf("Data = %q, want %q", line.Data, content)
	}
}

func TestReader_Next_CRLFLineAtExactMaxLineSize_NotRejected(t *testing.T) {
	const maxSize = 12
	content := `"` + strings.Repeat("a", maxSize-2) + `"`
	r := NewReader(strings.NewReader(content+"\r\n"), Options{MaxLineSize: maxSize})

	line, err := r.Next()
	if err != nil {
		t.Fatalf("Next(): unexpected error: %v (CRLF must not count toward MaxLineSize)", err)
	}
	if string(line.Data) != content {
		t.Errorf("Data = %q, want %q", line.Data, content)
	}
}

func TestCheckValidJSON_LargeArray_DoesNotAllocateProportionally(t *testing.T) {
	// Decoding into a Go value (as opposed to just validating the bytes)
	// allocates roughly once per element for a large array, breaking the
	// one-line memory bound a transcript reader promises. A validity check
	// that only scans the bytes should allocate a small, constant number
	// of times regardless of how many elements the line has.
	data := []byte("[" + strings.Repeat("1,", 100000) + "1]")

	allocs := testing.AllocsPerRun(5, func() {
		_ = checkValidJSON(data)
	})
	if allocs > 10 {
		t.Errorf("checkValidJSON allocated %.0f times for one 100000-element line, want a small constant number", allocs)
	}
}
