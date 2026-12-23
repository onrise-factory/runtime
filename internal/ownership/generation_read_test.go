//go:build linux || darwin

package ownership

import (
	"os"
	"testing"
)

// TestReadGenerationNeverCreatesDurableStateForAnUnboundAttempt proves
// ReadGeneration is a pure read: for an attempt whose generation was
// never bound, it reports ok=false with no error, and -- unlike
// ReserveGeneration/BindGeneration -- never creates the attempt's own
// directory or generation file as a side effect of merely checking.
func TestReadGenerationNeverCreatesDurableStateForAnUnboundAttempt(t *testing.T) {
	home := t.TempDir()
	generation, ok, err := ReadGeneration(home, "never-bound")
	if err != nil {
		t.Fatalf("ReadGeneration returned an error for an absent generation: %v", err)
	}
	if ok || generation != 0 {
		t.Fatalf("ReadGeneration(generation=%d, ok=%v), want (0, false)", generation, ok)
	}
	if _, statErr := os.Stat(AttemptDir(home, "never-bound")); !os.IsNotExist(statErr) {
		t.Fatalf("ReadGeneration created durable state: stat err = %v", statErr)
	}
	entries, err := os.ReadDir(home)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("ReadGeneration left entries under home: %v", entries)
	}
}

// TestReadGenerationReturnsTheDurablyBoundValue proves ReadGeneration
// sees exactly what BindGeneration already bound, with ok=true.
func TestReadGenerationReturnsTheDurablyBoundValue(t *testing.T) {
	home := t.TempDir()
	bound, err := BindGeneration(home, "bound-attempt")
	if err != nil {
		t.Fatal(err)
	}
	generation, ok, err := ReadGeneration(home, "bound-attempt")
	if err != nil {
		t.Fatal(err)
	}
	if !ok || generation != bound {
		t.Fatalf("ReadGeneration(generation=%d, ok=%v), want (%d, true)", generation, ok, bound)
	}
}

// TestReadGenerationRejectsAnInvalidAttemptID proves ReadGeneration
// validates attempt the same way every other ownership path does,
// rather than silently treating a malformed id as "not bound."
func TestReadGenerationRejectsAnInvalidAttemptID(t *testing.T) {
	home := t.TempDir()
	if _, _, err := ReadGeneration(home, "../escape"); err == nil {
		t.Fatal("want an error for an invalid attempt id")
	}
}
