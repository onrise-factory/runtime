//go:build linux || darwin

package engine_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/engine"
	"github.com/onrise-factory/runtime/internal/ownership"
	"github.com/onrise-factory/runtime/internal/store/sqlite"
)

// TestRecoverAttempt_IntentWithoutWorkflow_ResumesOnlyNamedAttempt is
// RecoverAttempt's positive restart case: two attempts (A and B) both
// crashed between Start's bookkeeping write and its RunWorkflow call
// (the same gap TestRecover_IntentWithoutWorkflow_Resumes exercises for
// the whole-home Recover). A fresh process that knows only about A's
// run+attempt calls RecoverAttempt for A alone. A resumes to completion
// through real DBOS; B, parked in the exact same crashed state, is left
// untouched -- never dispatched, never moved out of core.RunQueued --
// proving RecoverAttempt never "dispatches B through A".
func TestRecoverAttempt_IntentWithoutWorkflow_ResumesOnlyNamedAttempt(t *testing.T) {
	root := t.TempDir()
	store, err := sqlite.Open(context.Background(), sqlite.WithRoot(root))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	exec := &countedExecutor{}

	runA := createRun(t, store, "recover-attempt-a")
	attemptA := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	runB := createRun(t, store, "recover-attempt-b")
	attemptB := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}

	setup, err := engine.Open(context.Background(), root, store, exec)
	if err != nil {
		t.Fatalf("engine.Open (setup): %v", err)
	}
	for _, pair := range []struct {
		runID   string
		attempt core.Attempt
	}{{runA.ID, attemptA}, {runB.ID, attemptB}} {
		if err := store.WithTx(context.Background(), func(tx core.StoreTx) error {
			return tx.RecordAttemptIntent(context.Background(), pair.runID, pair.attempt)
		}); err != nil {
			t.Fatalf("RecordAttemptIntent: %v", err)
		}
		if err := engine.RecordIntentOnlyAttemptForTest(setup, pair.runID, pair.attempt); err != nil {
			t.Fatalf("record intent-only attempt: %v", err)
		}
	}
	if err := setup.Close(); err != nil {
		t.Fatalf("Close (setup): %v", err)
	}

	resumed, err := engine.Open(context.Background(), root, store, exec)
	if err != nil {
		t.Fatalf("engine.Open (resumed): %v", err)
	}
	defer func() { _ = resumed.Close() }()

	if err := resumed.RecoverAttempt(context.Background(), runA.ID, string(attemptA.ID)); err != nil {
		t.Fatalf("RecoverAttempt: %v", err)
	}

	pollUntil(t, core.RunSucceeded, func() core.RunState { return getRun(t, store, runA.ID).State })

	if got := getRun(t, store, runB.ID).State; got != core.RunQueued {
		t.Fatalf("unrelated run B state = %q, want %q (RecoverAttempt(A) must not touch B)", got, core.RunQueued)
	}
	if n := exec.calls.Load(); n != 1 {
		t.Fatalf("executor calls = %d, want 1 (only A's step ran)", n)
	}
}

// TestRecoverAttempt_RunMismatch_FailsClosedWithoutMutation proves the
// fail-closed contract: a runID that does not match attemptID's own
// bookkeeping is rejected before any mutation, including before the
// missing-workflow dispatch that would otherwise have run.
func TestRecoverAttempt_RunMismatch_FailsClosedWithoutMutation(t *testing.T) {
	root, store := openRootedStore(t)
	exec := &countedExecutor{}
	eng, err := engine.Open(context.Background(), root, store, exec)
	if err != nil {
		t.Fatalf("engine.Open: %v", err)
	}
	t.Cleanup(func() { _ = eng.Close() })

	run := createRun(t, store, "recover-attempt-mismatch")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	if err := store.WithTx(context.Background(), func(tx core.StoreTx) error {
		return tx.RecordAttemptIntent(context.Background(), run.ID, attempt)
	}); err != nil {
		t.Fatalf("RecordAttemptIntent: %v", err)
	}
	if err := engine.RecordIntentOnlyAttemptForTest(eng, run.ID, attempt); err != nil {
		t.Fatalf("record intent-only attempt: %v", err)
	}

	err = eng.RecoverAttempt(context.Background(), "some-other-run", string(attempt.ID))
	if !errors.Is(err, engine.ErrAttemptRunMismatch) {
		t.Fatalf("RecoverAttempt = %v, want ErrAttemptRunMismatch", err)
	}
	if got := getRun(t, store, run.ID).State; got != core.RunQueued {
		t.Fatalf("run state = %q, want %q (mismatch must not mutate)", got, core.RunQueued)
	}
	if n := exec.calls.Load(); n != 0 {
		t.Fatalf("executor calls = %d, want 0 (mismatch must never dispatch)", n)
	}
}

// TestRecoverAttempt_UnknownAttempt_FailsClosed proves the other
// fail-closed case: an attempt ID this package has no bookkeeping row
// for, and that core.Store never recorded any intent for under the
// given run either, has nothing to recover.
func TestRecoverAttempt_UnknownAttempt_FailsClosed(t *testing.T) {
	root, store := openRootedStore(t)
	eng, err := engine.Open(context.Background(), root, store, &countedExecutor{})
	if err != nil {
		t.Fatalf("engine.Open: %v", err)
	}
	t.Cleanup(func() { _ = eng.Close() })

	run := createRun(t, store, "recover-attempt-unknown")
	err = eng.RecoverAttempt(context.Background(), run.ID, string(core.NewAttemptID()))
	if !errors.Is(err, engine.ErrAttemptUnknown) {
		t.Fatalf("RecoverAttempt = %v, want ErrAttemptUnknown", err)
	}
}

// TestRecoverAttempt_ManagedOwnershipProvesSafeReplay is
// TestRecover_ManagedAttemptNeverLaunched_OwnershipProvesSafeReplay's
// narrow counterpart, over real DBOS: a managed attempt whose launch
// evidence never crossed authorization is admitted and dispatched by
// RecoverAttempt alone, with no whole-home Recover call at all.
func TestRecoverAttempt_ManagedOwnershipProvesSafeReplay(t *testing.T) {
	root, store := openRootedStore(t)
	run := createRun(t, store, "recover-attempt-managed-fenced")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	generation, err := ownership.BindGeneration(root, string(attempt.ID))
	if err != nil {
		t.Fatal(err)
	}

	exec := &countedExecutor{}
	eng, err := engine.Open(context.Background(), root, store, exec)
	if err != nil {
		t.Fatalf("engine.Open: %v", err)
	}
	t.Cleanup(func() { _ = eng.Close() })

	if err := engine.BindManagedAttemptForTest(context.Background(), eng, run.ID, attempt, generation); err != nil {
		t.Fatalf("bind: %v", err)
	}
	reserveOwnershipEvidence(t, eng, string(attempt.ID), generation)

	if err := eng.RecoverAttempt(context.Background(), run.ID, string(attempt.ID)); err != nil {
		t.Fatalf("RecoverAttempt: %v", err)
	}
	pollUntil(t, core.RunSucceeded, func() core.RunState { return getRun(t, store, run.ID).State })
	if n := exec.calls.Load(); n != 1 {
		t.Fatalf("executor calls = %d, want 1 (ownership proved safe replay)", n)
	}
}

// TestRecoverAttempt_ManagedOwnershipUnresolved_ParksWithoutDispatch is
// TestRecover_ManagedAttemptLaunchedAndRunning_OwnershipKeepsNeedsReconcile's
// narrow counterpart: launch evidence that crossed authorization cannot
// be proven safe to replay, so RecoverAttempt parks the run at
// needs_reconcile without admitting, dispatching or signalling it --
// the "fail closed ... on unresolved ownership" requirement.
func TestRecoverAttempt_ManagedOwnershipUnresolved_ParksWithoutDispatch(t *testing.T) {
	root, store := openRootedStore(t)
	run := createRun(t, store, "recover-attempt-managed-running")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	generation, err := ownership.BindGeneration(root, string(attempt.ID))
	if err != nil {
		t.Fatal(err)
	}

	exec := &countedExecutor{}
	eng, err := engine.Open(context.Background(), root, store, exec)
	if err != nil {
		t.Fatalf("engine.Open: %v", err)
	}
	t.Cleanup(func() { _ = eng.Close() })

	if err := engine.BindManagedAttemptForTest(context.Background(), eng, run.ID, attempt, generation); err != nil {
		t.Fatalf("bind: %v", err)
	}
	dir, record := reserveOwnershipEvidence(t, eng, string(attempt.ID), generation)
	if err := ownership.Launch(context.Background(), dir, record, func() (int, error) { return 424243, nil }); err != nil {
		t.Fatalf("ownership.Launch: %v", err)
	}

	if err := eng.RecoverAttempt(context.Background(), run.ID, string(attempt.ID)); err != nil {
		t.Fatalf("RecoverAttempt: %v", err)
	}
	if n := exec.calls.Load(); n != 0 {
		t.Fatalf("executor calls = %d, want 0 (live/uncertain ownership must never be replayed)", n)
	}
	if got := getRun(t, store, run.ID).State; got != core.RunNeedsReconcile {
		t.Fatalf("run state = %q, want %q", got, core.RunNeedsReconcile)
	}
}

// TestRecoverAttempt_PendingDecision_RedeliveredWithoutTouchingOtherRun
// proves the redelivery path stays scoped: attempt A has a decision
// reserved but never confirmed delivered (the crash gap fix round 4
// pass 2 documents); attempt B, on a different run, has its own
// reserved-but-undelivered decision. RecoverAttempt(A) redelivers A's
// decision and leaves B's reservation exactly as undelivered as it
// found it.
func TestRecoverAttempt_PendingDecision_RedeliveredWithoutTouchingOtherRun(t *testing.T) {
	root, store := openRootedStore(t)
	exec := &countedExecutor{}
	eng, err := engine.Open(context.Background(), root, store, exec)
	if err != nil {
		t.Fatalf("engine.Open: %v", err)
	}
	t.Cleanup(func() { _ = eng.Close() })

	runA := createRun(t, store, "recover-attempt-decision-a")
	attemptA := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	runB := createRun(t, store, "recover-attempt-decision-b")
	attemptB := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}

	for _, pair := range []struct {
		runID   string
		attempt core.Attempt
	}{{runA.ID, attemptA}, {runB.ID, attemptB}} {
		startErr := make(chan error, 1)
		go func(runID string, attempt core.Attempt) {
			startErr <- eng.Start(context.Background(), runID, attempt, "approval")
		}(pair.runID, pair.attempt)
		pollUntil(t, core.RunWaitingApproval, func() core.RunState { return getRun(t, store, pair.runID).State })
		if _, err := engine.ReserveDecisionForTest(context.Background(), eng, string(pair.attempt.ID), "alice", true); err != nil {
			t.Fatalf("ReserveDecisionForTest: %v", err)
		}
		select {
		case err := <-startErr:
			_ = err // Cancel/Send resolve the run's outcome; this only proves Start's goroutine unblocked.
		case <-time.After(2 * time.Second):
			t.Fatal("Start never returned after reaching the approval wait")
		}
	}

	if err := eng.RecoverAttempt(context.Background(), runA.ID, string(attemptA.ID)); err != nil {
		t.Fatalf("RecoverAttempt: %v", err)
	}
	pollUntil(t, core.RunSucceeded, func() core.RunState { return getRun(t, store, runA.ID).State })

	if _, _, ok, err := engine.DecidedDecisionForTest(context.Background(), eng, string(attemptB.ID)); err != nil || !ok {
		t.Fatalf("DecidedDecisionForTest(B) ok=%v err=%v, want a decision still reserved", ok, err)
	}
	if got := getRun(t, store, runB.ID).State; got != core.RunWaitingApproval {
		t.Fatalf("run B state = %q, want %q (RecoverAttempt(A) must not redeliver B's decision)", got, core.RunWaitingApproval)
	}
}
