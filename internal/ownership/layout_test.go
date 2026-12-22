//go:build linux || darwin

package ownership

import (
	"os"
	"strconv"
	"strings"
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
