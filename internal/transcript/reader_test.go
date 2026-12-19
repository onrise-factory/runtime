package transcript

import (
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
