package engine_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/engine"
	"github.com/onrise-factory/runtime/internal/store/sqlite"
)

// TestStart_AttemptAlreadyManaged_FailsClosedBeforeRunWorkflow proves the
// legacy Start path never proceeds to RunWorkflow for an attempt ID that
// already names a managed row: saveAttemptRow's guarded upsert affects
// zero rows in that case, and Start must surface that as
// ErrManagedAttemptConflict before ever launching a workflow, not
// silently continue as if its own write had landed.
func TestStart_AttemptAlreadyManaged_FailsClosedBeforeRunWorkflow(t *testing.T) {
	exec := &countedExecutor{}
	eng, store := newTestEngine(t, exec)
	run := createRun(t, store, "start-over-managed")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}

	if err := engine.BindManagedAttemptForTest(context.Background(), eng, run.ID, attempt, 5); err != nil {
		t.Fatalf("bind: %v", err)
	}

	err := eng.Start(context.Background(), run.ID, attempt, "")
	if !errors.Is(err, engine.ErrManagedAttemptConflict) {
		t.Fatalf("Start over managed attempt: err = %v, want ErrManagedAttemptConflict", err)
	}
	if n := exec.calls.Load(); n != 0 {
		t.Fatalf("executor calls = %d, want 0 (RunWorkflow must never be reached)", n)
	}

	managed, generation, mErr := engine.ManagedAttemptForTest(context.Background(), eng, string(attempt.ID))
	if mErr != nil {
		t.Fatalf("ManagedAttemptForTest: %v", mErr)
	}
	if !managed || generation != 5 {
		t.Fatalf("managed=%v generation=%d after rejected Start, want unchanged managed=true generation=5", managed, generation)
	}
}

// TestRecover_ManagedAttemptMissingWorkflow_NeverStarted proves the
// "missing" replay case: a managed row with no DBOS workflow at all is
// never handed to RunWorkflow by Recover -- it is left exactly as found,
// not guessed into running, since this package has no ownership-proof
// check yet to admit it.
func TestRecover_ManagedAttemptMissingWorkflow_NeverStarted(t *testing.T) {
	exec := &countedExecutor{}
	eng, store := newTestEngine(t, exec)
	run := createRun(t, store, "recover-managed-missing")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}

	if err := engine.BindManagedAttemptForTest(context.Background(), eng, run.ID, attempt, 9); err != nil {
		t.Fatalf("bind: %v", err)
	}

	if err := eng.Recover(context.Background()); err != nil {
		t.Fatalf("Recover: %v", err)
	}

	if n := exec.calls.Load(); n != 0 {
		t.Fatalf("executor calls after Recover = %d, want 0 (managed attempt must never be started without proof)", n)
	}
	got := getRun(t, store, run.ID)
	if got.State != core.RunQueued {
		t.Fatalf("run state after Recover = %q, want unchanged %q", got.State, core.RunQueued)
	}
}

// TestRecover_ManagedAttemptMidFlightReplay_FailsClosedWithoutRunningStep
// proves the "restart/queued" replay case: an attempt started under the
// legacy path, then marked managed before a crash (simulating Factory
// #100 Gate 2's own, separate activation work landing mid-flight), must
// never have its step re-run or its run silently resumed when a later
// process's Recover launches DBOS and that attempt's own PENDING
// workflow replays -- it must fail closed instead, leaving the run
// exactly as it was.
func TestRecover_ManagedAttemptMidFlightReplay_FailsClosedWithoutRunningStep(t *testing.T) {
	root := t.TempDir()
	store, err := sqlite.Open(context.Background(), sqlite.WithRoot(root))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	run := createRun(t, store, "recover-managed-midflight")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}

	exec1 := &countedExecutor{}
	first, err := engine.Open(context.Background(), root, store, exec1)
	if err != nil {
		t.Fatalf("engine.Open (first): %v", err)
	}
	if err := first.Start(context.Background(), run.ID, attempt, "g1"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	waiting := getRun(t, store, run.ID)
	if waiting.State != core.RunWaitingApproval {
		t.Fatalf("run state after Start = %q, want %q", waiting.State, core.RunWaitingApproval)
	}
	if n := exec1.calls.Load(); n != 1 {
		t.Fatalf("executor calls after Start = %d, want 1", n)
	}

	if err := engine.MarkManagedForTest(context.Background(), first, string(attempt.ID), 13); err != nil {
		t.Fatalf("MarkManagedForTest: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("Close (first): %v", err)
	}

	exec2 := &countedExecutor{}
	second, err := engine.Open(context.Background(), root, store, exec2)
	if err != nil {
		t.Fatalf("engine.Open (second): %v", err)
	}
	t.Cleanup(func() { _ = second.Close() })

	if err := second.Recover(context.Background()); err != nil {
		t.Fatalf("Recover: %v", err)
	}

	// Launch()'s own replay runs asynchronously (AC4): give it a short,
	// bounded window to run and fail closed.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}

	if n := exec2.calls.Load(); n != 0 {
		t.Fatalf("executor calls after replay = %d, want 0 (managed attempt must never resume its step without proof)", n)
	}
	got := getRun(t, store, run.ID)
	if got.State != core.RunWaitingApproval {
		t.Fatalf("run state after replay = %q, want unchanged %q", got.State, core.RunWaitingApproval)
	}
}
