package host

import (
	"os"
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

// TestAttemptGeneration_InterleavesWithEngineSideProviderOnSameAttempt is
// the real engine-host interleaving Factory #100 Gate 2 depends on:
// host's own real launch path (attemptGeneration) and the engine's own
// managed-generation provider (which, in production, calls
// ownership.ReserveGeneration directly -- see engine.WithManagedGenerationProvider's
// callers in pipeline.go and recovery.go) race for the very same,
// brand-new attempt from two different call paths into one shared
// protocol, not two independently maintained ones. Every racing caller,
// on either side, must agree on the one value that protocol minted, and
// a losing mint's own temp file must never linger.
func TestAttemptGeneration_InterleavesWithEngineSideProviderOnSameAttempt(t *testing.T) {
	root := t.TempDir()
	const n = 6
	results, errs := make([]uint64, n), make([]error, n)
	var wg sync.WaitGroup
	wg.Add(n)
	for i := range n {
		i := i
		if i%2 == 0 {
			go func() { defer wg.Done(); results[i], errs[i] = attemptGeneration(root, "attempt-interleaved") }()
		} else {
			go func() {
				defer wg.Done()
				results[i], _, errs[i] = ownership.ReserveGeneration(root, "attempt-interleaved")
			}()
		}
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil || results[i] == 0 || results[i] != results[0] {
			t.Fatalf("call %d: result=%d err=%v, want non-zero %d", i, results[i], err, results[0])
		}
	}
	entries, err := os.ReadDir(ownership.AttemptDir(root, "attempt-interleaved"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp-") {
			t.Fatalf("losing mint's temp file %q not cleaned up", e.Name())
		}
	}
}
