package admission_test

import (
	"context"
	"errors"
	"testing"

	blobfs "github.com/onrise-factory/runtime/internal/blob/fs"
	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/engine/admission"
	"github.com/onrise-factory/runtime/internal/engine/internal/dispatch"
	"github.com/onrise-factory/runtime/internal/executor/host"
)

// TestManagedDispatchGenerationDelegatesToTheNestedIssuer proves this
// package's facade is exactly dispatch.Verify's read-only view.
func TestManagedDispatchGenerationDelegatesToTheNestedIssuer(t *testing.T) {
	ctx := dispatch.Grant(context.Background(), "attempt-a", "run_agent", 7)

	if gen, ok := admission.ManagedDispatchGeneration(ctx, "attempt-a", "run_agent"); !ok || gen != 7 {
		t.Fatalf("ManagedDispatchGeneration = (ok=%v gen=%d), want ok=true gen=7", ok, gen)
	}
	if _, ok := admission.ManagedDispatchGeneration(ctx, "attempt-b", "run_agent"); ok {
		t.Fatal("grant for attempt-a accepted for attempt-b")
	}
	if _, ok := admission.ManagedDispatchGeneration(context.Background(), "attempt-a", "run_agent"); ok {
		t.Fatal("unstamped ctx reported a genuine proof")
	}
}

// TestRealHostExecutorRunManagedRequiresAGenuineEngineGrant is the
// trusted-engine-side end-to-end proof: this file, living under
// internal/engine/admission/, can mint via dispatch.Grant exactly as
// workflow.go does; internal/executor/host itself cannot. RunManaged
// refuses on a plain ctx, reaches past authorization only with a
// genuine, correctly scoped grant, and a grant for a different
// attempt or step never carries over.
func TestRealHostExecutorRunManagedRequiresAGenuineEngineGrant(t *testing.T) {
	home := t.TempDir()
	blobs, err := blobfs.New(blobfs.WithRoot(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = blobs.Close() })
	// No claude binary on PATH: past authorization, resolveClaudePath
	// fails deterministically with ErrClaudeNotFound.
	e := host.New(blobs, host.WithEnv([]string{"PATH=" + t.TempDir()}), host.WithFencedHome(home))
	input := core.StepInput{WorkDir: t.TempDir(), RunID: "r", AttemptID: "a", StepID: "run_agent"}

	if _, err := e.RunManaged(context.Background(), input); !errors.Is(err, host.ErrUnauthorizedLaunch) {
		t.Fatalf("RunManaged on a plain ctx error = %v, want ErrUnauthorizedLaunch", err)
	}

	ctx := dispatch.Grant(context.Background(), "a", "run_agent", 1)
	if _, err := e.RunManaged(ctx, input); !errors.Is(err, host.ErrClaudeNotFound) {
		t.Fatalf("RunManaged with a genuine grant error = %v, want past authorization (ErrClaudeNotFound)", err)
	}

	// No reusable stale grant across attempts or steps.
	wrongAttempt := dispatch.Grant(context.Background(), "other-attempt", "run_agent", 1)
	if _, err := e.RunManaged(wrongAttempt, input); !errors.Is(err, host.ErrUnauthorizedLaunch) {
		t.Fatalf("RunManaged with another attempt's grant error = %v, want ErrUnauthorizedLaunch", err)
	}
	wrongStep := dispatch.Grant(context.Background(), "a", "other_step", 1)
	if _, err := e.RunManaged(wrongStep, input); !errors.Is(err, host.ErrUnauthorizedLaunch) {
		t.Fatalf("RunManaged with another step's grant error = %v, want ErrUnauthorizedLaunch", err)
	}
}
