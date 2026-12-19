package transcript

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const (
	heapTestLineCount = 20
	heapTestLineBytes = 10 * 1024 * 1024
	heapTestMaxHeap   = 64 * 1024 * 1024
)

func TestReader_Scan200MBFile_HeapStaysUnder64MiB(t *testing.T) {
	path := filepath.Join(t.TempDir(), "transcript.jsonl")
	writeHeapTestFile(t, path)

	runtime.GC()

	start := time.Now()
	f, err := os.Open(path) //nolint:gosec // test-controlled path in t.TempDir()
	if err != nil {
		t.Fatalf("os.Open: %v", err)
	}
	defer func() { _ = f.Close() }()

	r := NewReader(f, Options{})

	var m runtime.MemStats
	var maxHeap uint64
	lines := 0
	for {
		_, err := r.Next()
		if err != nil {
			break
		}
		lines++
		runtime.GC()
		runtime.ReadMemStats(&m)
		if m.HeapAlloc > maxHeap {
			maxHeap = m.HeapAlloc
		}
	}
	elapsed := time.Since(start)

	if lines != heapTestLineCount {
		t.Fatalf("read %d lines, want %d", lines, heapTestLineCount)
	}
	if maxHeap >= heapTestMaxHeap {
		t.Errorf("max HeapAlloc = %d bytes, want < %d bytes", maxHeap, heapTestMaxHeap)
	}
	if elapsed >= 60*time.Second {
		t.Errorf("scan took %s, want < 60s", elapsed)
	}
}

func writeHeapTestFile(t *testing.T, path string) {
	t.Helper()

	f, err := os.Create(path) //nolint:gosec // test-controlled path in t.TempDir()
	if err != nil {
		t.Fatalf("os.Create: %v", err)
	}
	defer func() { _ = f.Close() }()

	w := bufio.NewWriterSize(f, 1024*1024)
	defer func() { _ = w.Flush() }()

	payload := strings.Repeat("a", heapTestLineBytes)
	for i := 0; i < heapTestLineCount; i++ {
		if _, err := fmt.Fprintf(w, `{"data":"%s"}`+"\n", payload); err != nil {
			t.Fatalf("write line %d: %v", i+1, err)
		}
	}
}
