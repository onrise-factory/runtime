//go:build linux || darwin

package engine_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/engine"
	"github.com/onrise-factory/runtime/internal/ownership"
)

// TestStartVsStartFreshManaged_IdenticalInputsDivergeOnEntryPointAlone is
// the direct rebuttal to the one risk this activation must never carry:
// plain Start, even opened WithManagedGeneration, must stay fail-closed.
// Both halves here use byte-for-byte identical setup -- the same
// ownership.BindGeneration call, the same countedExecutor, no
// pre-existing evidence -- so the only variable is which public method
// is called. Start parks (0 calls, needs_reconcile); StartFreshManaged
// dispatches (1 call, succeeded). TestStart_WithManagedGeneration_BindsManagedRow
// is untouched and keeps proving the Start half on its own.
func TestStartVsStartFreshManaged_IdenticalInputsDivergeOnEntryPointAlone(t *testing.T) {
	ctx := context.Background()

	setup := func(t *testing.T, runName string) (eng *engine.Engine, store core.Store, run core.Run, attempt core.Attempt, exec *countedExecutor) {
		t.Helper()
		root, store := openRootedStore(t)
		run = createRun(t, store, runName)
		attempt = core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
		generation, err := ownership.BindGeneration(root, string(attempt.ID))
		if err != nil {
			t.Fatal(err)
		}
		exec = &countedExecutor{}
		eng, err = engine.Open(ctx, root, store, exec, engine.WithManagedGeneration(generation))
		if err != nil {
			t.Fatalf("engine.Open: %v", err)
		}
		t.Cleanup(func() { _ = eng.Close() })
		return eng, store, run, attempt, exec
	}

	t.Run("Start_alone_still_parks", func(t *testing.T) {
		eng, store, run, attempt, exec := setup(t, "diverge-start")
		done := make(chan error, 1)
		go func() { done <- eng.Start(ctx, run.ID, attempt, "") }()
		pollUntil(t, core.RunNeedsReconcile, func() core.RunState { return getRun(t, store, run.ID).State })
		if n := exec.calls.Load(); n != 0 {
			t.Fatalf("executor calls = %d, want 0 (plain Start must stay fail-closed)", n)
		}
		if err := eng.Cancel(ctx, run.ID, attempt, getRun(t, store, run.ID).Version); err != nil {
			t.Fatalf("Cancel: %v", err)
		}
		select {
		case err := <-done:
			_ = err // Cancel's own Store write already decided the run's outcome; this only proves Start's blocked goroutine unblocked.
		case <-time.After(2 * time.Second):
			t.Fatal("Start's blocked goroutine never returned after Cancel")
		}
	})

	t.Run("StartFreshManaged_dispatches", func(t *testing.T) {
		eng, store, run, attempt, exec := setup(t, "diverge-fresh")
		if err := eng.StartFreshManaged(ctx, run.ID, attempt, ""); err != nil {
			t.Fatalf("StartFreshManaged: %v", err)
		}
		if n := exec.calls.Load(); n != 1 {
			t.Fatalf("executor calls = %d, want 1 (genuine live dispatch)", n)
		}
		if got := getRun(t, store, run.ID).State; got != core.RunSucceeded {
			t.Fatalf("run state = %q, want %q", got, core.RunSucceeded)
		}
	})
}

// TestStartFreshManaged_DispatchesGenuinelyNewAttemptWithoutExternalAdmission
// proves Factory #100's fresh-start activation on its own narrowly scoped
// entry point: a genuinely new managed attempt -- durably bound via
// ownership.BindGeneration, never launched before, no DBOS workflow
// registered for it yet -- dispatches its one step and reaches a
// terminal run state from StartFreshManaged alone, with nobody ever
// calling AdmitManagedAttempt or Recover.
func TestStartFreshManaged_DispatchesGenuinelyNewAttemptWithoutExternalAdmission(t *testing.T) {
	ctx := context.Background()
	root, store := openRootedStore(t)
	run := createRun(t, store, "fresh-managed-dispatch")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	generation, err := ownership.BindGeneration(root, string(attempt.ID))
	if err != nil {
		t.Fatal(err)
	}

	exec := &countedExecutor{}
	eng, err := engine.Open(ctx, root, store, exec, engine.WithManagedGeneration(generation))
	if err != nil {
		t.Fatalf("engine.Open: %v", err)
	}
	t.Cleanup(func() { _ = eng.Close() })

	done := make(chan error, 1)
	go func() { done <- eng.StartFreshManaged(ctx, run.ID, attempt, "") }()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("StartFreshManaged: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("StartFreshManaged never returned; the fresh attempt parked instead of dispatching")
	}

	if n := exec.calls.Load(); n != 1 {
		t.Fatalf("executor calls = %d, want 1 (genuine live dispatch)", n)
	}
	if got := getRun(t, store, run.ID).State; got != core.RunSucceeded {
		t.Fatalf("run state = %q, want %q", got, core.RunSucceeded)
	}
	managed, boundGeneration, err := engine.ManagedAttemptForTest(ctx, eng, string(attempt.ID))
	if err != nil {
		t.Fatalf("ManagedAttemptForTest: %v", err)
	}
	if !managed || boundGeneration != generation {
		t.Fatalf("managed=%v generation=%d, want managed=true generation=%d", managed, boundGeneration, generation)
	}
}

// TestStartFreshManaged_RequiresManagedGeneration proves the entry point
// refuses outright on an Engine not opened WithManagedGeneration --
// never silently falling back to the unmanaged path.
func TestStartFreshManaged_RequiresManagedGeneration(t *testing.T) {
	ctx := context.Background()
	eng, store := newTestEngine(t, &countedExecutor{})
	run := createRun(t, store, "fresh-managed-not-managed")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}

	err := eng.StartFreshManaged(ctx, run.ID, attempt, "")
	if !errors.Is(err, engine.ErrFreshManagedStartNotManaged) {
		t.Fatalf("error = %v, want ErrFreshManagedStartNotManaged", err)
	}
}

// TestStartFreshManaged_RepeatedCallForSameAttemptConflicts proves a
// duplicate call for an attempt already bound -- by an earlier
// StartFreshManaged call, successful or not -- hits the same
// bindManagedAttempt conflict Start itself would, never a second,
// independent admission that could re-admit a stale or duplicate
// attempt.
func TestStartFreshManaged_RepeatedCallForSameAttemptConflicts(t *testing.T) {
	ctx := context.Background()
	root, store := openRootedStore(t)
	run := createRun(t, store, "fresh-managed-repeated")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	generation, err := ownership.BindGeneration(root, string(attempt.ID))
	if err != nil {
		t.Fatal(err)
	}
	eng, err := engine.Open(ctx, root, store, &countedExecutor{}, engine.WithManagedGeneration(generation))
	if err != nil {
		t.Fatalf("engine.Open: %v", err)
	}
	t.Cleanup(func() { _ = eng.Close() })

	if err := eng.StartFreshManaged(ctx, run.ID, attempt, ""); err != nil {
		t.Fatalf("first StartFreshManaged: %v", err)
	}
	err = eng.StartFreshManaged(ctx, run.ID, attempt, "")
	if !errors.Is(err, engine.ErrManagedAttemptConflict) {
		t.Fatalf("repeated StartFreshManaged error = %v, want ErrManagedAttemptConflict", err)
	}
}

// TestAdmitFreshManagedAttempt_RefusesWhenAnotherEngineHoldsTheClaim
// proves the cross-process exclusivity guard: a second Engine instance
// over the same home, which never itself bound or claimed the attempt,
// cannot admit it while the first Engine's own claim (acquired via
// Recover's claimPendingManaged sweep) is still held open.
func TestAdmitFreshManagedAttempt_RefusesWhenAnotherEngineHoldsTheClaim(t *testing.T) {
	ctx := context.Background()
	root, store := openRootedStore(t)
	run := createRun(t, store, "fresh-managed-second-engine")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	generation, err := ownership.BindGeneration(root, string(attempt.ID))
	if err != nil {
		t.Fatal(err)
	}

	first, err := engine.Open(ctx, root, store, &countedExecutor{})
	if err != nil {
		t.Fatalf("engine.Open (first): %v", err)
	}
	t.Cleanup(func() { _ = first.Close() })
	if err := engine.BindManagedAttemptForTest(ctx, first, run.ID, attempt, generation); err != nil {
		t.Fatalf("bind: %v", err)
	}
	// Recover's own claimPendingManaged sweep claims every managed,
	// non-terminal row before this call returns -- the same claim Start
	// would have taken, held open for as long as first stays open.
	if err := first.Recover(ctx); err != nil {
		t.Fatalf("Recover: %v", err)
	}

	second, err := engine.Open(ctx, root, store, &countedExecutor{})
	if err != nil {
		t.Fatalf("engine.Open (second): %v", err)
	}
	t.Cleanup(func() { _ = second.Close() })

	admitted, err := engine.AdmitFreshManagedAttemptForTest(ctx, second, string(attempt.ID))
	if err != nil {
		t.Fatalf("AdmitFreshManagedAttemptForTest: %v", err)
	}
	if admitted {
		t.Fatal("admitted = true, want false: the first engine still holds this attempt's exclusive claim")
	}
	if engine.IsAdmittedForTest(second, string(attempt.ID)) {
		t.Fatal("second engine admitted an attempt it never claimed")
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
