package host

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/onrise-factory/runtime/internal/ownership"
)

// TestAttemptGeneration_NeverRemintsOverExistingEvidence proves the marker is read back, not reminted, on every later call.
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

// TestAttemptGeneration_ConcurrentMintsPublishExactlyOneValue regresses a
// race where a caller observed path before its content was synced.
func TestAttemptGeneration_ConcurrentMintsPublishExactlyOneValue(t *testing.T) {
	root := t.TempDir()
	const n = 6
	results, errs := make([]uint64, n), make([]error, n)
	var wg sync.WaitGroup
	wg.Add(n)
	for i := range n {
		go func(i int) { defer wg.Done(); results[i], errs[i] = attemptGeneration(root, "attempt-concurrent") }(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil || results[i] == 0 || results[i] != results[0] {
			t.Fatalf("call %d: result=%d err=%v, want non-zero %d", i, results[i], err, results[0])
		}
	}
	entries, err := os.ReadDir(ownership.AttemptDir(root, "attempt-concurrent"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp-") {
			t.Fatalf("losing mint's temp file %q not cleaned up", e.Name())
		}
	}
}

// TestAttemptGeneration_SyncsFileAndDirectory proves the marker's directory is left syncable without error.
func TestAttemptGeneration_SyncsFileAndDirectory(t *testing.T) {
	root := t.TempDir()
	if _, err := attemptGeneration(root, "attempt-sync"); err != nil {
		t.Fatal(err)
	}
	if err := syncDir(ownership.AttemptDir(root, "attempt-sync")); err != nil {
		t.Fatalf("directory holding the generation marker is not syncable: %v", err)
	}
}

// TestSyncDir_ReportsAMissingDirectory proves syncDir's error is not swallowed.
func TestSyncDir_ReportsAMissingDirectory(t *testing.T) {
	err := syncDir(filepath.Join(t.TempDir(), "missing"))
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("err = %v, want os.ErrNotExist", err)
	}
}

// TestAttemptGeneration_FailedDirectorySyncThenRetrySucceeds injects a
// one-shot fsync failure for the marker's directory: a retry must read
// the already-written marker back unchanged and retry the sync.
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

// failSyncFor fails syncDirFunc for target, counting calls; restore undoes it early.
func failSyncFor(t *testing.T, target string) (calls *int, restore func()) {
	t.Helper()
	original := syncDirFunc
	t.Cleanup(func() { syncDirFunc = original })
	n := 0
	syncDirFunc = func(d string) error {
		if d != target {
			return original(d)
		}
		n++
		return errors.New("injected parent sync failure")
	}
	return &n, func() { syncDirFunc = original }
}

// TestAttemptGeneration_ParentDirectorySyncFailureAbortsBeforeWriting: a
// failed parent sync must fail closed before the marker is ever created.
func TestAttemptGeneration_ParentDirectorySyncFailureAbortsBeforeWriting(t *testing.T) {
	root := t.TempDir()
	failSyncFor(t, root)
	if _, err := attemptGeneration(root, "attempt-parent"); err == nil {
		t.Fatal("want an error when a newly created directory's parent sync fails")
	}
	if _, err := os.Stat(ownership.GenerationFile(root, "attempt-parent")); !os.IsNotExist(err) {
		t.Fatal("generation marker must not be written when directory preparation failed")
	}
}

// TestAttemptGeneration_RetryAfterParentSyncFailureStillSyncsExistingDir
// proves a retry does not skip the parent sync just because MkdirAll
// already created the directory: both calls must still fail.
func TestAttemptGeneration_RetryAfterParentSyncFailureStillSyncsExistingDir(t *testing.T) {
	root := t.TempDir()
	calls, restore := failSyncFor(t, root)
	if _, err := attemptGeneration(root, "attempt-existing"); err == nil {
		t.Fatal("want an error on the first call")
	}
	if _, err := os.Stat(ownership.AttemptDir(root, "attempt-existing")); err != nil {
		t.Fatalf("directory must already exist on disk after MkdirAll: %v", err)
	}
	if _, err := attemptGeneration(root, "attempt-existing"); err == nil {
		t.Fatal("retry must still fail: the parent sync must not be skipped just because the directory already exists")
	}
	if *calls < 2 {
		t.Fatalf("syncDirFunc(root) was called %d times, want at least 2", *calls)
	}

	restore()
	if _, err := attemptGeneration(root, "attempt-existing"); err != nil {
		t.Fatalf("retry after a fixed sync failed: %v", err)
	}
}
