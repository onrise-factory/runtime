//go:build linux || darwin

package ownership

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// TestBindGeneration_MintsOnceAndReusesOnLaterCalls proves Factory
// #100 Gate 2's "one generation per attempt, never two independently
// minted ones": a second call for the same attempt -- standing in for
// a restart finding the same attempt again -- must return exactly what
// the first call durably wrote, not a fresh value.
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
		t.Fatalf("second bind (simulated restart) minted %d, want reused %d", second, first)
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
// report fresh=true.
func TestReserveGeneration_ReportsFreshOnlyForTheMintingCall(t *testing.T) {
	home := t.TempDir()
	generation, fresh, err := ReserveGeneration(home, "attempt1")
	if err != nil {
		t.Fatal(err)
	}
	if !fresh {
		t.Fatal("first-ever reservation reported fresh=false")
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

// TestReserveGeneration_FitsSQLiteSignedInteger proves a minted
// generation always fits where the engine's own attempts table (a
// signed int64 column) will eventually need to store it.
func TestReserveGeneration_FitsSQLiteSignedInteger(t *testing.T) {
	home := t.TempDir()
	for i := range 32 {
		generation, _, err := ReserveGeneration(home, "attempt-range-"+strconv.Itoa(i))
		if err != nil {
			t.Fatal(err)
		}
		if generation == 0 || generation > math.MaxInt64 {
			t.Fatalf("generation %d is outside SQLite's signed int64 range", generation)
		}
	}
}

// TestReserveGeneration_ConcurrentMintsPublishExactlyOneValue regresses
// a race where a caller observed path before its content was synced:
// every racing caller for the same brand-new attempt must agree on one
// value, and a losing mint's own temp file must never linger.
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

// TestReserveGeneration_ParentDirectorySyncFailureAbortsBeforeWriting: a
// failed parent sync must fail closed before the marker is ever
// created -- the uncertain-proof path must never leave behind a value
// nobody can trust was durable.
func TestReserveGeneration_ParentDirectorySyncFailureAbortsBeforeWriting(t *testing.T) {
	home := t.TempDir()
	original := syncDirFunc
	t.Cleanup(func() { syncDirFunc = original })
	syncDirFunc = func(d string) error {
		if d == home {
			return errors.New("injected parent sync failure")
		}
		return original(d)
	}
	if _, _, err := ReserveGeneration(home, "attempt-parent"); err == nil {
		t.Fatal("want an error when a newly created directory's parent sync fails")
	}
	if _, err := os.Stat(GenerationFile(home, "attempt-parent")); !os.IsNotExist(err) {
		t.Fatal("generation marker must not be written when directory preparation failed")
	}
}

// TestLaunchDir_DistinctPerStepWithinOneAttempt proves "distinct
// per-launch identity paths": two stages of the same attempt (the
// pipeline's existing two-launches-per-attempt shape) must never share
// an ownership directory, matching Reserve's refusal to silently
// replace a prior terminal record.
func TestLaunchDir_DistinctPerStepWithinOneAttempt(t *testing.T) {
	home := t.TempDir()
	first, err := LaunchDir(home, "attempt1", "step-a")
	if err != nil {
		t.Fatal(err)
	}
	second, err := LaunchDir(home, "attempt1", "step-b")
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatalf("two launches of one attempt share a directory: %q", first)
	}
}

// TestLaunchDir_RestartOfSameStepReusesTheSameDirectory proves "restart
// reuse": LaunchDir is a pure function of attempt and stepID, so a
// restarted launch of the same step is handed back the identical
// directory rather than a fresh one it would have no evidence for.
func TestLaunchDir_RestartOfSameStepReusesTheSameDirectory(t *testing.T) {
	home := t.TempDir()
	first, err := LaunchDir(home, "attempt1", "step-a")
	if err != nil {
		t.Fatal(err)
	}
	restarted, err := LaunchDir(home, "attempt1", "step-a")
	if err != nil {
		t.Fatal(err)
	}
	if first != restarted {
		t.Fatalf("restart derived %q, want reused %q", restarted, first)
	}
}

func TestLaunchDir_UnambiguousOnCaseInsensitiveFilesystems(t *testing.T) {
	home := t.TempDir()
	steps := []string{"0/run_agent", "0_run_agent", "Run_Agent", "run_agent"}
	seen := map[string]bool{}
	for _, step := range steps {
		path, err := LaunchDir(home, "attempt1", step)
		if err != nil {
			t.Fatal(err)
		}
		key := strings.ToLower(path)
		if seen[key] {
			t.Fatalf("step %q collides at %q", step, path)
		}
		seen[key] = true
		if again, err := LaunchDir(home, "attempt1", step); err != nil || again != path {
			t.Fatalf("restart of %q returned %q, %v; want %q", step, again, err, path)
		}
	}
}

func TestGeneration_RejectsUnsafeAttemptsWithoutWriting(t *testing.T) {
	for _, attempt := range []string{"", ".", "..", "../escape", "a/b", `a\b`, "a\n", "a:b", "é"} {
		t.Run(strconv.Quote(attempt), func(t *testing.T) {
			root := t.TempDir()
			home := filepath.Join(root, "home")
			for _, call := range []struct {
				name string
				fn   func() error
			}{
				{"reserve", func() error { _, _, err := ReserveGeneration(home, attempt); return err }},
				{"bind", func() error { _, err := BindGeneration(home, attempt); return err }},
			} {
				if err := call.fn(); err == nil {
					t.Errorf("%s accepted unsafe attempt %q", call.name, attempt)
				}
			}
			entries, err := os.ReadDir(root)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Fatalf("unsafe attempt %q mutated filesystem: %v", attempt, entries)
			}
		})
	}
}

func TestGeneration_RejectsSymlinkedAttemptWithoutOutsideWrites(t *testing.T) {
	home := t.TempDir()
	outside := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, AttemptsSubdir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, AttemptDir(home, "safe")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReserveGeneration(home, "safe"); err == nil {
		t.Fatal("reservation followed an attempt directory symlink")
	}
	entries, err := os.ReadDir(outside)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("reservation wrote outside home: %v", entries)
	}
}

func TestAttemptDir_DistinguishesCaseOnMacOS(t *testing.T) {
	home := t.TempDir()
	a := strings.ToLower(AttemptDir(home, "Attempt"))
	b := strings.ToLower(AttemptDir(home, "attempt"))
	if a == b {
		t.Fatalf("case-folded attempt paths collide: %q", a)
	}
}

// TestLaunchDir_RejectsPathTraversal proves an attempt ID containing a
// path separator -- which would otherwise escape its own attempt
// directory -- is rejected rather than silently joined into a path
// outside it, and that an empty attempt or step is rejected too.
func TestLaunchDir_RejectsPathTraversal(t *testing.T) {
	home := t.TempDir()
	for _, tc := range []struct{ attempt, step string }{
		{"../escape", "step"},
		{"a/b", "step"},
		{"", "step"},
		{"attempt1", ""},
		{"attempt1", "line\nbreak"},
	} {
		if _, err := LaunchDir(home, tc.attempt, tc.step); err == nil {
			t.Fatalf("LaunchDir(%q, %q) did not reject invalid input", tc.attempt, tc.step)
		}
	}
}
