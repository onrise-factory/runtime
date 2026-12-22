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
)

// This package cannot import the nested dispatch package at all, so
// it has no way to mint a genuine proof; every input below is refused
// the same way, before anything else about it is reached.
func TestFencedHomeRunManagedRefusesWithoutGenuineDispatchProof(t *testing.T) {
	for name, input := range map[string]core.StepInput{
		"missing both":    {WorkDir: "w", RunID: "r"},
		"missing attempt": {WorkDir: "w", RunID: "r", StepID: "run_agent"},
		"missing step":    {WorkDir: "w", RunID: "r", AttemptID: "a"},
		"ordinary":        {WorkDir: "w", RunID: "r", AttemptID: "a", StepID: "run_agent"},
	} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			marker := filepath.Join(t.TempDir(), "argv")
			e := host.New(newFakeBlobStore(), host.WithClaudePath(fakeClaudeBin), host.WithEnv(baseEnv("FAKECLAUDE_ARGV_OUT="+marker)), host.WithFencedHome(home))
			input.WorkDir = t.TempDir()
			if _, err := e.RunManaged(context.Background(), input); !errors.Is(err, host.ErrUnauthorizedLaunch) {
				t.Fatalf("RunManaged(%s) error = %v, want ErrUnauthorizedLaunch", name, err)
			}
			if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("agent ran despite no genuine dispatch proof: %v", statErr)
			}
		})
	}
}

// WithFencedHome("") fails closed instead of silently running the
// agent unfenced: a configuration bug, never a downgrade.
func TestFencedHomeEmptyNeverDowngradesToUnfenced(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "argv")
	e := host.New(newFakeBlobStore(), host.WithClaudePath(fakeClaudeBin), host.WithEnv(baseEnv("FAKECLAUDE_ARGV_OUT="+marker)), host.WithFencedHome(""))
	_, err := e.RunManaged(context.Background(), core.StepInput{WorkDir: t.TempDir(), RunID: "r", AttemptID: "a", StepID: "run_agent"})
	if !errors.Is(err, host.ErrUnauthorizedLaunch) {
		t.Fatalf("RunManaged error = %v, want ErrUnauthorizedLaunch", err)
	}
	if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("agent ran unfenced despite empty fenced home: %v", statErr)
	}
}

// Self-deriving the attempt's own correct, durably bound generation
// and calling RunManaged on a plain ctx still gets no privileged
// entry: RunManaged accepts no generation argument to match at all.
func TestFencedHomeRunManagedRefusesSelfDerivedGenerationWithoutDispatchProof(t *testing.T) {
	home := t.TempDir()
	marker := filepath.Join(t.TempDir(), "argv")
	e := host.New(newFakeBlobStore(), host.WithClaudePath(fakeClaudeBin), host.WithEnv(baseEnv("FAKECLAUDE_ARGV_OUT="+marker)), host.WithFencedHome(home))
	input := core.StepInput{WorkDir: t.TempDir(), RunID: "r", AttemptID: "unmanaged", StepID: "run_agent"}

	if _, err := ownership.BindGeneration(home, "unmanaged"); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := e.RunManaged(ctx, input); !errors.Is(err, host.ErrUnauthorizedLaunch) {
		t.Fatalf("RunManaged on a plain ctx error = %v, want ErrUnauthorizedLaunch", err)
	}
	if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("agent ran despite no genuine dispatch proof: %v", statErr)
	}
}

// A WithFencedHome Executor's own Run never performs the real
// dynamic fenced launch itself, for any attempt or step. Only
// RunManaged, called directly, does.
func TestFencedHomeOrdinaryRunNeverPerformsTheDynamicFencedLaunch(t *testing.T) {
	home := t.TempDir()
	marker := filepath.Join(t.TempDir(), "argv")
	e := host.New(newFakeBlobStore(), host.WithClaudePath(fakeClaudeBin), host.WithEnv(baseEnv("FAKECLAUDE_ARGV_OUT="+marker)), host.WithFencedHome(home))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	for _, input := range []core.StepInput{
		{WorkDir: t.TempDir(), RunID: "r", AttemptID: "a", StepID: "run_agent"},
		{WorkDir: t.TempDir(), RunID: "r"},
	} {
		if _, err := e.Run(ctx, input); !errors.Is(err, host.ErrUnauthorizedLaunch) {
			t.Fatalf("Run(%+v) error = %v, want ErrUnauthorizedLaunch", input, err)
		}
	}

	if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("agent ran despite no RunManaged call: %v", statErr)
	}
}
