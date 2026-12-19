package transcript

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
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

	// Sample HeapAlloc from a separate goroutine while the scan runs,
	// without forcing a GC in between samples: a sample taken only after
	// Next() returns (optionally GC'd first) can miss a transient
	// mid-decode peak that is already collected by the time that sample
	// is read.
	var maxHeap atomic.Uint64
	stopSampling := make(chan struct{})
	samplingDone := make(chan struct{})
	go func() {
		defer close(samplingDone)
		var m runtime.MemStats
		ticker := time.NewTicker(time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stopSampling:
				return
			case <-ticker.C:
				runtime.ReadMemStats(&m)
				for {
					cur := maxHeap.Load()
					if m.HeapAlloc <= cur || maxHeap.CompareAndSwap(cur, m.HeapAlloc) {
						break
					}
				}
			}
		}
	}()

	lines := 0
	for {
		_, err := r.Next()
		if err != nil {
			break
		}
		lines++
	}
	close(stopSampling)
	<-samplingDone
	elapsed := time.Since(start)

	if lines != heapTestLineCount {
		t.Fatalf("read %d lines, want %d", lines, heapTestLineCount)
	}
	if got := maxHeap.Load(); got >= heapTestMaxHeap {
		t.Errorf("max HeapAlloc = %d bytes, want < %d bytes", got, heapTestMaxHeap)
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
