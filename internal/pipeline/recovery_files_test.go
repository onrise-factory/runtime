package pipeline

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/onrise-factory/runtime/internal/core"
)

func TestRecoveryFiles_InterruptedStepRoundTrip(t *testing.T) {
	home := t.TempDir()
	if err := writeStep(home, "run1", "attempt1", interruptedStep{Stage: "write", Kind: core.StepRunAgent, Status: stepInProgress}); err != nil {
		t.Fatal(err)
	}
	got, err := readStep(home, "run1", "attempt1")
	if err != nil || got.Stage != "write" || got.Kind != core.StepRunAgent || got.Status != stepInProgress {
		t.Fatalf("record = %+v, %v", got, err)
	}
	path, _ := attemptFile(home, "run1", "attempt1", stepFile)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %o", info.Mode().Perm())
	}
	opened, err := os.Open(path) //nolint:gosec // test-owned path
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = opened.Close() }()
	if err := writeStep(home, "run1", "attempt1", interruptedStep{Stage: "next", Kind: core.StepCommit, Status: stepInProgress}); err != nil {
		t.Fatal(err)
	}
	got, err = readStep(home, "run1", "attempt1")
	if err != nil || got.Stage != "next" {
		t.Fatalf("replacement = %+v, %v", got, err)
	}
	if _, err := attemptFile(home, "../escape", "attempt1", stepFile); err == nil {
		t.Fatal("accepted escaping run ID")
	}
	if _, err := attemptFile(home, "run1", "../escape", stepFile); err == nil {
		t.Fatal("accepted escaping attempt ID")
	}
	oldData, err := io.ReadAll(opened)
	if err != nil || !bytes.Contains(oldData, []byte(`"stage":"write"`)) {
		t.Fatalf("old reader saw partial replacement: %s, %v", oldData, err)
	}
	if err := os.WriteFile(filepath.Join(home, "runs", "run1", "attempts", "attempt1", stepFile), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readStep(home, "run1", "attempt1"); err == nil {
		t.Fatal("accepted truncated JSON")
	}
}
