//go:build linux || darwin

package doctor

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// TestCheckServer_FIFOWarnsPromptly proves a non-regular-file
// onrise.pid (a FIFO with no writer, which blocks open(2) for reading
// forever) is never opened at all: the check must recognize it via
// Lstat and WARN immediately, rather than hang.
func TestCheckServer_FIFOWarnsPromptly(t *testing.T) {
	home := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(home, "onrise.pid"), 0o600); err != nil {
		t.Fatalf("Mkfifo: %v", err)
	}

	done := make(chan Check, 1)
	go func() { done <- checkServer(home) }()

	select {
	case check := <-done:
		if check.Level != WARN {
			t.Errorf("Level = %v, want WARN (detail: %s)", check.Level, check.Detail)
		}
		if check.Detail == "" {
			t.Error("Detail = empty, want a fix hint")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("checkServer did not return within 2s: it likely blocked opening the FIFO")
	}
}
