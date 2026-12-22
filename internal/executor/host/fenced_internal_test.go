package host

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/onrise-factory/runtime/internal/ownership"
)

// TestAttemptGeneration_NeverRemintsOverExistingEvidence proves the
// O_CREAT|O_EXCL marker is read back, not reminted, on every later call.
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

// TestAttemptGeneration_SyncsFileAndDirectory proves the marker's own
// directory is left in a state syncDir can fsync again without error.
func TestAttemptGeneration_SyncsFileAndDirectory(t *testing.T) {
	root := t.TempDir()
	if _, err := attemptGeneration(root, "attempt-sync"); err != nil {
		t.Fatal(err)
	}
	if err := syncDir(ownership.AttemptDir(root, "attempt-sync")); err != nil {
		t.Fatalf("directory holding the generation marker is not syncable: %v", err)
	}
}

// TestSyncDir_ReportsAMissingDirectory proves syncDir's error is not
// swallowed, so attemptGeneration can fail closed on it.
func TestSyncDir_ReportsAMissingDirectory(t *testing.T) {
	err := syncDir(filepath.Join(t.TempDir(), "missing"))
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("err = %v, want os.ErrNotExist", err)
	}
}

// TestAttemptGeneration_FailedDirectorySyncThenRetrySucceeds injects a
// one-shot fsync failure for the marker's own directory (deterministic,
// since a real fsync failure is not reproducible by picking a path): the
// marker is already written by then, so a retry must read it back
// unchanged, and must retry the sync rather than silently bypass it.
func TestAttemptGeneration_FailedDirectorySyncThenRetrySucceeds(t *testing.T) {
	root := t.TempDir()
	dir := ownership.AttemptDir(root, "attempt-retry")
	original := syncDirFunc
	t.Cleanup(func() { syncDirFunc = original })

	failNext := true
	var synced []string
	syncDirFunc = func(d string) error {
		synced = append(synced, d)
		if d == dir && failNext {
			failNext = false
			return errors.New("injected fsync failure")
		}
		return original(d)
	}

	if _, err := attemptGeneration(root, "attempt-retry"); err == nil {
		t.Fatal("want an error when the generation directory's sync fails")
	}
	data, err := os.ReadFile(ownership.GenerationFile(root, "attempt-retry"))
	if err != nil {
		t.Fatalf("marker was not durably written before the sync failed: %v", err)
	}
	first := strings.TrimSpace(string(data))

	synced = nil
	generation, err := attemptGeneration(root, "attempt-retry")
	if err != nil {
		t.Fatalf("retry after a fixed sync failed: %v", err)
	}
	if strconv.FormatUint(generation, 10) != first {
		t.Fatalf("retry reminted %d over existing evidence %s", generation, first)
	}
	resynced := false
	for _, d := range synced {
		if d == dir {
			resynced = true
		}
	}
	if !resynced {
		t.Fatal("retry's read path must retry the directory sync, not bypass the earlier failure")
	}
}

// TestAttemptGeneration_ParentDirectorySyncFailureAbortsBeforeWriting
// injects a one-shot fsync failure for root, the parent of the newly
// created AttemptsSubdir: preparing the directory must fail closed
// before the generation file is ever created.
func TestAttemptGeneration_ParentDirectorySyncFailureAbortsBeforeWriting(t *testing.T) {
	root := t.TempDir()
	original := syncDirFunc
	t.Cleanup(func() { syncDirFunc = original })
	syncDirFunc = func(d string) error {
		if d == root {
			return errors.New("injected parent sync failure")
		}
		return original(d)
	}

	if _, err := attemptGeneration(root, "attempt-parent"); err == nil {
		t.Fatal("want an error when a newly created directory's parent sync fails")
	}
	if _, err := os.Stat(ownership.GenerationFile(root, "attempt-parent")); !os.IsNotExist(err) {
		t.Fatal("generation marker must not be written when directory preparation failed")
	}
}
