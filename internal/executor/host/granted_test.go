package host_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/executor/host"
	"github.com/onrise-factory/runtime/internal/ownership"
	"github.com/onrise-factory/runtime/internal/pipeline/grant"
)

// This package cannot mint a grant.Grant: only internal/pipeline can.
// The tests below use only the zero-value grant.Grant{} or RunGranted's
// own read-only check; the richer cases needing a real grant (wrong
// step/attempt, duplicate, cross-run, cancellation) live in
// internal/pipeline.

// TestRunGrantedRejectsZeroValueGrant proves the zero-value grant.Grant
// never authorizes a launch, and that this is rejected before any
// durable state is touched at all (ownership.ReadGeneration runs first
// and is itself a pure read).
func TestRunGrantedRejectsZeroValueGrant(t *testing.T) {
	home := t.TempDir()
	marker := filepath.Join(t.TempDir(), "argv")
	e := host.New(newFakeBlobStore(), host.WithClaudePath(fakeClaudeBin), host.WithEnv(baseEnv("FAKECLAUDE_ARGV_OUT="+marker)), host.WithFencedHome(home))
	input := core.StepInput{WorkDir: t.TempDir(), RunID: "r", AttemptID: "a", StepID: "0/run_agent"}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := e.RunGranted(ctx, input, grant.Grant{}); !errors.Is(err, host.ErrFencedStartup) {
		t.Fatalf("RunGranted error = %v, want ErrFencedStartup", err)
	}
	if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("agent ran despite an empty grant: %v", statErr)
	}
}

// TestRunGrantedRejectsAnUnboundAttemptWithoutMintingAGeneration proves
// RunGranted's own check is strictly read-only: for an attempt whose
// generation was never bound, it fails closed and never creates the
// generation file or attempt directory as a side effect of checking.
func TestRunGrantedRejectsAnUnboundAttemptWithoutMintingAGeneration(t *testing.T) {
	home := t.TempDir()
	marker := filepath.Join(t.TempDir(), "argv")
	e := host.New(newFakeBlobStore(), host.WithClaudePath(fakeClaudeBin), host.WithEnv(baseEnv("FAKECLAUDE_ARGV_OUT="+marker)), host.WithFencedHome(home))
	input := core.StepInput{WorkDir: t.TempDir(), RunID: "r", AttemptID: "never-bound", StepID: "0/run_agent"}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := e.RunGranted(ctx, input, grant.Grant{}); !errors.Is(err, host.ErrFencedStartup) {
		t.Fatalf("RunGranted error = %v, want ErrFencedStartup", err)
	}
	if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("agent ran despite an unbound attempt: %v", statErr)
	}
	if _, statErr := os.Stat(ownership.GenerationFile(home, "never-bound")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("RunGranted minted a generation as a side effect of checking: stat err = %v", statErr)
	}
	if _, statErr := os.Stat(ownership.AttemptDir(home, "never-bound")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("RunGranted created the attempt directory as a side effect of checking: stat err = %v", statErr)
	}
}

// TestRunGrantedRejectsAnEmptyFencedHome proves RunGranted fails closed
// for a misconfigured, empty fenced home.
func TestRunGrantedRejectsAnEmptyFencedHome(t *testing.T) {
	e := host.New(newFakeBlobStore())
	input := core.StepInput{WorkDir: t.TempDir(), RunID: "r", AttemptID: "a", StepID: "0/run_agent"}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := e.RunGranted(ctx, input, grant.Grant{}); !errors.Is(err, host.ErrFencedStartup) {
		t.Fatalf("RunGranted error = %v, want ErrFencedStartup", err)
	}
}
