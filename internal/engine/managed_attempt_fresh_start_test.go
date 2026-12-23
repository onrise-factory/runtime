//go:build linux || darwin

package engine_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/engine"
	"github.com/onrise-factory/runtime/internal/ownership"
)

// TestStart_WithManagedGeneration_FreshAttemptDispatchesWithoutExternalAdmission
// proves Factory #100's fresh-start activation: a genuinely new managed
// attempt -- durably bound via ownership.BindGeneration, never launched
// before, no DBOS workflow registered for it yet -- dispatches its one
// step through the real engine path and reaches a terminal run state
// from Start alone, with nobody ever calling AdmitManagedAttempt or
// Recover. TestStart_WithManagedGeneration_BindsManagedRow (unchanged)
// already proves the complementary case: once any evidence exists, or a
// second engine already holds the claim, this same attempt still parks
// fail-closed exactly as before.
func TestStart_WithManagedGeneration_FreshAttemptDispatchesWithoutExternalAdmission(t *testing.T) {
	root, store := openRootedStore(t)
	run := createRun(t, store, "fresh-managed-dispatch")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	generation, err := ownership.BindGeneration(root, string(attempt.ID))
	if err != nil {
		t.Fatal(err)
	}

	exec := &countedExecutor{}
	eng, err := engine.Open(context.Background(), root, store, exec, engine.WithManagedGeneration(generation))
	if err != nil {
		t.Fatalf("engine.Open: %v", err)
	}
	t.Cleanup(func() { _ = eng.Close() })

	done := make(chan error, 1)
	go func() { done <- eng.Start(context.Background(), run.ID, attempt, "") }()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Start never returned; the fresh attempt parked instead of dispatching")
	}

	if n := exec.calls.Load(); n != 1 {
		t.Fatalf("executor calls = %d, want 1 (genuine live dispatch)", n)
	}
	if got := getRun(t, store, run.ID).State; got != core.RunSucceeded {
		t.Fatalf("run state = %q, want %q", got, core.RunSucceeded)
	}
	managed, boundGeneration, err := engine.ManagedAttemptForTest(context.Background(), eng, string(attempt.ID))
	if err != nil {
		t.Fatalf("ManagedAttemptForTest: %v", err)
	}
	if !managed || boundGeneration != generation {
		t.Fatalf("managed=%v generation=%d, want managed=true generation=%d", managed, boundGeneration, generation)
	}
}

// TestAdmitFreshManagedAttempt_RefusesWhenCanonicalStepEvidenceExists proves
// the fresh-dispatch admission never takes a shortcut once any ownership
// evidence already exists at the attempt's canonical first launch step --
// not only Fenced evidence, the one proveManagedLaunches itself accepts,
// but a bare Reserved record too. "No evidence at all" is the bar, so
// this refuses and leaves admission to the existing, unchanged
// proof-based path.
func TestAdmitFreshManagedAttempt_RefusesWhenCanonicalStepEvidenceExists(t *testing.T) {
	ctx := context.Background()
	root, store := openRootedStore(t)
	eng, err := engine.Open(ctx, root, store, &countedExecutor{})
	if err != nil {
		t.Fatalf("engine.Open: %v", err)
	}
	t.Cleanup(func() { _ = eng.Close() })
	run := createRun(t, store, "fresh-managed-evidence-exists")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}

	generation, err := ownership.BindGeneration(root, string(attempt.ID))
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.BindManagedAttemptForTest(ctx, eng, run.ID, attempt, generation); err != nil {
		t.Fatalf("bind: %v", err)
	}

	dir, err := engine.OwnershipLaunchDirForTest(eng, string(attempt.ID))
	if err != nil {
		t.Fatalf("OwnershipLaunchDirForTest: %v", err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir launch dir: %v", err)
	}
	record := ownership.Record{Attempt: filepath.Base(dir), Generation: generation, Nonce: "pre-existing", HelperPID: os.Getpid(), HelperStart: time.Now().Unix()}
	if err := ownership.Reserve(ctx, dir, record); err != nil {
		t.Fatalf("ownership.Reserve: %v", err)
	}

	admitted, err := engine.AdmitFreshManagedAttemptForTest(ctx, eng, string(attempt.ID))
	if err != nil {
		t.Fatalf("AdmitFreshManagedAttemptForTest: %v", err)
	}
	if admitted {
		t.Fatal("admitted = true, want false: canonical step already holds evidence")
	}
	if engine.IsAdmittedForTest(eng, string(attempt.ID)) {
		t.Fatal("attempt was admitted despite pre-existing evidence")
	}
}

// TestAdmitFreshManagedAttempt_RefusesWhenWorkflowAlreadyRegistered proves
// the second, independent guard: even with no launch-directory evidence
// at all, an attempt ID that already has its own DBOS workflow
// registered -- this is not genuinely a first RunWorkflow call -- is
// refused too.
func TestAdmitFreshManagedAttempt_RefusesWhenWorkflowAlreadyRegistered(t *testing.T) {
	ctx := context.Background()
	root, store := openRootedStore(t)
	eng, err := engine.Open(ctx, root, store, &countedExecutor{})
	if err != nil {
		t.Fatalf("engine.Open: %v", err)
	}
	t.Cleanup(func() { _ = eng.Close() })
	run := createRun(t, store, "fresh-managed-workflow-exists")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}

	// An ordinary unmanaged Start registers a real DBOS workflow for this
	// exact attempt ID and runs it to completion.
	if err := eng.Start(ctx, run.ID, attempt, ""); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if got := getRun(t, store, run.ID).State; got != core.RunSucceeded {
		t.Fatalf("run state = %q, want %q", got, core.RunSucceeded)
	}

	generation, err := ownership.BindGeneration(root, string(attempt.ID))
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.MarkManagedForTest(ctx, eng, string(attempt.ID), generation); err != nil {
		t.Fatalf("MarkManagedForTest: %v", err)
	}

	admitted, err := engine.AdmitFreshManagedAttemptForTest(ctx, eng, string(attempt.ID))
	if err != nil {
		t.Fatalf("AdmitFreshManagedAttemptForTest: %v", err)
	}
	if admitted {
		t.Fatal("admitted = true, want false: a workflow already exists for this attempt ID")
	}
	if engine.IsAdmittedForTest(eng, string(attempt.ID)) {
		t.Fatal("attempt was admitted despite an already-registered workflow")
	}
}
