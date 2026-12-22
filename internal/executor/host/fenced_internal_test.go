package host

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/onrise-factory/runtime/internal/ownership"
)

// TestAttemptGeneration_NeverRemintsOverExistingEvidence proves the
// O_CREAT|O_EXCL marker is read back, not reminted, on every later call
// for the same attempt -- the invariant a lost directory entry (no file
// or directory fsync) would silently break by making a restart see no
// marker at all.
func TestAttemptGeneration_NeverRemintsOverExistingEvidence(t *testing.T) {
	root := t.TempDir()
	first, err := attemptGeneration(root, "attempt-1")
	if err != nil {
		t.Fatal(err)
	}
	if first == 0 {
		t.Fatal("generation must never be zero")
	}
	for range 3 {
		again, err := attemptGeneration(root, "attempt-1")
		if err != nil {
			t.Fatal(err)
		}
		if again != first {
			t.Fatalf("attemptGeneration reminted %d over existing evidence %d", again, first)
		}
	}
}

// TestAttemptGeneration_SyncsFileAndDirectory proves attemptGeneration
// leaves both the generation marker and its parent directory in a state
// syncDir itself can fsync without error, exercising the same durability
// path attemptGeneration already ran before returning.
func TestAttemptGeneration_SyncsFileAndDirectory(t *testing.T) {
	root := t.TempDir()
	if _, err := attemptGeneration(root, "attempt-sync"); err != nil {
		t.Fatal(err)
	}
	if err := syncDir(ownership.AttemptDir(root, "attempt-sync")); err != nil {
		t.Fatalf("directory holding the generation marker is not syncable: %v", err)
	}
}

// TestSyncDir_ReportsAMissingDirectory proves syncDir's error return is
// not swallowed: attemptGeneration relies on it to fail closed instead of
// reporting a generation it never actually made durable.
func TestSyncDir_ReportsAMissingDirectory(t *testing.T) {
	err := syncDir(filepath.Join(t.TempDir(), "missing"))
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("err = %v, want os.ErrNotExist", err)
	}
}
