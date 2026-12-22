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

// TestFencedHomeRunManagedRefusesWithoutGenuineDispatchProof is this
// package's negative coverage of Factory #100's admission boundary,
// on a plain, unstamped ctx: internal/executor/host cannot import
// internal/engine/internal/dispatch at all -- it lives nested under
// internal/engine, and Go's own internal-import rule restricts it to
// code rooted there -- so this package has no way to mint a genuine
// proof for itself, whatever it derives or how it constructs ctx.
// Every one of these malformed-or-ordinary inputs is refused the
// same way, before the specific thing wrong (or not wrong) with each
// is ever reached: admission is checked first, unconditionally.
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

// TestFencedHomeEmptyNeverDowngradesToUnfenced proves WithFencedHome("")
// fails closed instead of silently running the agent unfenced, even
// before admission is considered: a caller that opted into fencing
// but passed no home has a configuration bug, and RunManaged's own
// admission refusal (there being no genuine proof here either) masks
// nothing -- the agent never runs either way.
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

// TestFencedHomeRunManagedRefusesSelfDerivedGenerationWithoutDispatchProof
// proves Factory #100's "resolve at source" fix still holds: a caller
// that fetches the attempt's own correct, durably bound generation
// itself -- the same public ownership.BindGeneration call the real
// launch path uses internally -- and calls RunManaged on a plain,
// unstamped ctx still gets no privileged entry: generation matching
// the ownership file is not evidence of the engine's own managed
// admission, and RunManaged accepts no generation argument to match
// it against in the first place.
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

// TestFencedHomeOrdinaryRunNeverPerformsTheDynamicFencedLaunch proves
// Factory #100's positive admission boundary: a WithFencedHome
// Executor's own Run -- the one every wrapper, embedding, alias or
// opaque delegate around it ultimately reaches, whatever shape it
// has -- never performs the real dynamic fenced launch itself, for
// any attempt or step, before doing any work for it. Only RunManaged,
// called directly, does.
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
