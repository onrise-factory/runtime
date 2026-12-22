package host

import "testing"

// TestAttemptGeneration_NeverRemintsOverExistingEvidence proves the
// O_CREAT|O_EXCL marker is read back, not reminted, on every later call
// for the same attempt -- the invariant a lost directory entry (no file
// or directory fsync) would silently break by making a restart see no
// marker at all. attemptGeneration itself now only delegates to
// ownership.ReserveGeneration (the one mint-and-fsync protocol engine's
// own generation binding also uses, not a second, independently
// maintained copy of it); that protocol's own durability, including
// fault-injected directory-sync retry coverage, is exercised by
// internal/ownership's own tests, not duplicated here.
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
