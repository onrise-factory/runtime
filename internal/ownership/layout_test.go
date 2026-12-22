//go:build linux || darwin

package ownership

import (
	"errors"
	"math"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// TestBindGeneration_MintsOnceAndReusesOnLaterCalls proves Factory
// #100 Gate 2's "one generation per attempt, never two independently
// minted ones": a second call for the same attempt must return exactly
// what the first call durably wrote, not a fresh value, and that value
// must already be on disk at GenerationFile -- the same file the
// engine's own managed-generation provider and host's later real
// launch both read.
func TestBindGeneration_MintsOnceAndReusesOnLaterCalls(t *testing.T) {
	home := t.TempDir()
	first, err := BindGeneration(home, "attempt1")
	if err != nil {
		t.Fatal(err)
	}
	if first == 0 {
		t.Fatal("bound generation is zero")
	}
	data, err := os.ReadFile(GenerationFile(home, "attempt1")) //nolint:gosec // test-only fixed path under t.TempDir()
	if err != nil {
		t.Fatalf("generation not durably on disk after bind: %v", err)
	}
	if strings.TrimSpace(string(data)) != strconv.FormatUint(first, 10) {
		t.Fatalf("file holds %q, want %d", data, first)
	}
	second, err := BindGeneration(home, "attempt1")
	if err != nil {
		t.Fatal(err)
	}
	if second != first {
		t.Fatalf("second bind minted %d, want reused %d", second, first)
	}
}

// TestBindGeneration_DifferentAttemptsGetDifferentGenerations guards
// against a degenerate implementation that always returns the same
// constant: two distinct attempts must not collide.
func TestBindGeneration_DifferentAttemptsGetDifferentGenerations(t *testing.T) {
	home := t.TempDir()
	a, err := BindGeneration(home, "attempt-a")
	if err != nil {
		t.Fatal(err)
	}
	b, err := BindGeneration(home, "attempt-b")
	if err != nil {
		t.Fatal(err)
	}
	if a == b {
		t.Fatalf("two different attempts minted the same generation %d", a)
	}
}

// TestReserveGeneration_ReportsFreshOnlyForTheMintingCall proves the
// positive-proof signal Factory #100's admission wiring depends on: a
// brand-new attempt's own first call is the only one that can ever
// report fresh=true. A second call -- standing in for a restart or a
// replay that finds this attempt's generation already on disk from an
// earlier process -- must report fresh=false even though it still
// returns the same value: missing evidence of staleness (a readable,
// well-formed file) is not positive proof of newness, and must never
// be treated as if it were.
func TestReserveGeneration_ReportsFreshOnlyForTheMintingCall(t *testing.T) {
	home := t.TempDir()
	generation, fresh, err := ReserveGeneration(home, "attempt1")
	if err != nil {
		t.Fatal(err)
	}
	if !fresh {
		t.Fatal("first-ever reservation reported fresh=false")
	}
	if generation == 0 {
		t.Fatal("bound generation is zero")
	}
	again, fresh, err := ReserveGeneration(home, "attempt1")
	if err != nil {
		t.Fatal(err)
	}
	if fresh {
		t.Fatal("a reservation that found an existing generation file reported fresh=true")
	}
	if again != generation {
		t.Fatalf("second reservation returned %d, want reused %d", again, generation)
	}
}

// TestBindGeneration_IsReserveGenerationWithoutFreshness proves
// BindGeneration (host's and callers that only need the value) is the
// same durable protocol as ReserveGeneration, not a second,
// independently maintained copy of it.
func TestBindGeneration_IsReserveGenerationWithoutFreshness(t *testing.T) {
	home := t.TempDir()
	viaBind, err := BindGeneration(home, "attempt-shared")
	if err != nil {
		t.Fatal(err)
	}
	viaReserve, _, err := ReserveGeneration(home, "attempt-shared")
	if err != nil {
		t.Fatal(err)
	}
	if viaBind != viaReserve {
		t.Fatalf("BindGeneration = %d, ReserveGeneration = %d, want equal", viaBind, viaReserve)
	}
}

// TestReserveGeneration_FitsSQLiteSignedInteger proves a real bug this
// work's own pipeline-level test caught directly: engine_attempts.generation
// is a SQLite INTEGER column, which the driver binds as a signed int64,
// and a full 64-bit random value with its high bit set fails that bind
// outright ("values with high bit set are not supported"). Every minted
// generation must fit in [1, math.MaxInt64], not the full uint64 range.
func TestReserveGeneration_FitsSQLiteSignedInteger(t *testing.T) {
	home := t.TempDir()
	for i := range 64 {
		generation, _, err := ReserveGeneration(home, "attempt-range-"+strconv.Itoa(i))
		if err != nil {
			t.Fatal(err)
		}
		if generation == 0 || generation > math.MaxInt64 {
			t.Fatalf("generation %d is outside SQLite's signed int64 range", generation)
		}
	}
}

// TestReserveGeneration_ConcurrentMintsPublishExactlyOneValue regresses a
// race where a caller observed path before its content was synced: every
// racing caller for the same brand-new attempt must agree on one value,
// and a losing mint's own temp file must never linger.
func TestReserveGeneration_ConcurrentMintsPublishExactlyOneValue(t *testing.T) {
	home := t.TempDir()
	const n = 6
	results, errs := make([]uint64, n), make([]error, n)
	var wg sync.WaitGroup
	wg.Add(n)
	for i := range n {
		go func(i int) { defer wg.Done(); results[i], _, errs[i] = ReserveGeneration(home, "attempt-concurrent") }(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil || results[i] == 0 || results[i] != results[0] {
			t.Fatalf("call %d: result=%d err=%v, want non-zero %d", i, results[i], err, results[0])
		}
	}
	entries, err := os.ReadDir(AttemptDir(home, "attempt-concurrent"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp-") {
			t.Fatalf("losing mint's temp file %q not cleaned up", e.Name())
		}
	}
}

// TestReserveGeneration_SyncsFileAndDirectory proves the marker's
// directory is left syncable without error.
func TestReserveGeneration_SyncsFileAndDirectory(t *testing.T) {
	home := t.TempDir()
	if _, _, err := ReserveGeneration(home, "attempt-sync"); err != nil {
		t.Fatal(err)
	}
	if err := syncDir(AttemptDir(home, "attempt-sync")); err != nil {
		t.Fatalf("directory holding the generation marker is not syncable: %v", err)
	}
}

// TestSyncDir_ReportsAMissingDirectory proves syncDir's error is not
// swallowed.
func TestSyncDir_ReportsAMissingDirectory(t *testing.T) {
	err := syncDir(t.TempDir() + "/missing")
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("err = %v, want os.ErrNotExist", err)
	}
}

// TestReserveGeneration_FailedDirectorySyncThenRetrySucceeds injects a
// one-shot fsync failure for the marker's directory: a retry must read
// the already-written marker back unchanged and retry the sync.
func TestReserveGeneration_FailedDirectorySyncThenRetrySucceeds(t *testing.T) {
	home := t.TempDir()
	dir := AttemptDir(home, "attempt-retry")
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

	if _, _, err := ReserveGeneration(home, "attempt-retry"); err == nil {
		t.Fatal("want an error when the generation directory's sync fails")
	}
	data, err := os.ReadFile(GenerationFile(home, "attempt-retry")) //nolint:gosec // test-only fixed path under t.TempDir()
	if err != nil {
		t.Fatalf("marker was not durably written before the sync failed: %v", err)
	}
	first := strings.TrimSpace(string(data))

	synced = nil
	generation, _, err := ReserveGeneration(home, "attempt-retry")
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

// TestReserveGeneration_ParentDirectorySyncFailureAbortsBeforeWriting: a
// failed parent sync must fail closed before the marker is ever created.
func TestReserveGeneration_ParentDirectorySyncFailureAbortsBeforeWriting(t *testing.T) {
	home := t.TempDir()
	failSyncFor(t, home)
	if _, _, err := ReserveGeneration(home, "attempt-parent"); err == nil {
		t.Fatal("want an error when a newly created directory's parent sync fails")
	}
	if _, err := os.Stat(GenerationFile(home, "attempt-parent")); !os.IsNotExist(err) {
		t.Fatal("generation marker must not be written when directory preparation failed")
	}
}

// TestReserveGeneration_RetryAfterParentSyncFailureStillSyncsExistingDir
// proves a retry does not skip the parent sync just because MkdirAll
// already created the directory: both calls must still fail.
func TestReserveGeneration_RetryAfterParentSyncFailureStillSyncsExistingDir(t *testing.T) {
	home := t.TempDir()
	calls, restore := failSyncFor(t, home)
	if _, _, err := ReserveGeneration(home, "attempt-existing"); err == nil {
		t.Fatal("want an error on the first call")
	}
	if _, err := os.Stat(AttemptDir(home, "attempt-existing")); err != nil {
		t.Fatalf("directory must already exist on disk after MkdirAll: %v", err)
	}
	if _, _, err := ReserveGeneration(home, "attempt-existing"); err == nil {
		t.Fatal("retry must still fail: the parent sync must not be skipped just because the directory already exists")
	}
	if *calls < 2 {
		t.Fatalf("syncDirFunc(home) was called %d times, want at least 2", *calls)
	}

	restore()
	if _, _, err := ReserveGeneration(home, "attempt-existing"); err != nil {
		t.Fatalf("retry after a fixed sync failed: %v", err)
	}
}
