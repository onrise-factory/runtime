//go:build linux || darwin

package engine_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/engine"
	"github.com/onrise-factory/runtime/internal/ownership"
	"github.com/onrise-factory/runtime/internal/store/sqlite"
)

// mustOpenEngine opens an Engine over root/store/exec or fails the test,
// trimming the repeated open-and-check boilerplate every case below
// needs at least once. label, if non-empty, is folded into the failure
// message to tell multiple opens in one test apart.
func mustOpenEngine(t *testing.T, root string, store core.Store, exec core.Executor, label string) *engine.Engine {
	t.Helper()
	eng, err := engine.Open(context.Background(), root, store, exec)
	if err != nil {
		if label != "" {
			t.Fatalf("engine.Open (%s): %v", label, err)
		}
		t.Fatalf("engine.Open: %v", err)
	}
	return eng
}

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

	setup := mustOpenEngine(t, root, store, exec, "setup")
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

	resumed := mustOpenEngine(t, root, store, exec, "resumed")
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
	eng := mustOpenEngine(t, root, store, exec, "")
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

	err := eng.RecoverAttempt(context.Background(), "some-other-run", string(attempt.ID))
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
	eng := mustOpenEngine(t, root, store, &countedExecutor{}, "")
	t.Cleanup(func() { _ = eng.Close() })

	run := createRun(t, store, "recover-attempt-unknown")
	err := eng.RecoverAttempt(context.Background(), run.ID, string(core.NewAttemptID()))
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
	eng := mustOpenEngine(t, root, store, exec, "")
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
	eng := mustOpenEngine(t, root, store, exec, "")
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
	eng := mustOpenEngine(t, root, store, exec, "")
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

// TestRecoverAttempt_ValidatesBeforeAnyLaunch proves pass 1 review item
// (1): a mismatched runID for an attempt row that does exist must be
// rejected before RecoverAttempt ever triggers this Engine's one-time
// DBOS bootstrap. If validation ran after ensureLaunched, a fresh Engine
// would still pay for (and could still be poisoned by) a home-wide
// Launch/claim pass before ever learning the request was invalid. This
// proves the opposite: the bootstrap plumbing (onLaunchAttempt's own
// observation hook) is never even reached.
func TestRecoverAttempt_ValidatesBeforeAnyLaunch(t *testing.T) {
	root, store := openRootedStore(t)
	eng := mustOpenEngine(t, root, store, &countedExecutor{}, "")
	t.Cleanup(func() { _ = eng.Close() })

	launchAttempted := false
	engine.SetLaunchAttemptHookForTest(eng, func() { launchAttempted = true })

	run := createRun(t, store, "recover-attempt-validate-before-launch")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	if err := store.WithTx(context.Background(), func(tx core.StoreTx) error {
		return tx.RecordAttemptIntent(context.Background(), run.ID, attempt)
	}); err != nil {
		t.Fatalf("RecordAttemptIntent: %v", err)
	}
	if err := engine.RecordIntentOnlyAttemptForTest(eng, run.ID, attempt); err != nil {
		t.Fatalf("record intent-only attempt: %v", err)
	}

	err := eng.RecoverAttempt(context.Background(), "some-other-run", string(attempt.ID))
	if !errors.Is(err, engine.ErrAttemptRunMismatch) {
		t.Fatalf("RecoverAttempt = %v, want ErrAttemptRunMismatch", err)
	}
	if launchAttempted {
		t.Fatal("RecoverAttempt triggered the DBOS bootstrap before validating the mismatched request")
	}

	// Unknown attempt, no Store intent either: same requirement.
	launchAttempted = false
	err = eng.RecoverAttempt(context.Background(), run.ID, string(core.NewAttemptID()))
	if !errors.Is(err, engine.ErrAttemptUnknown) {
		t.Fatalf("RecoverAttempt = %v, want ErrAttemptUnknown", err)
	}
	if launchAttempted {
		t.Fatal("RecoverAttempt triggered the DBOS bootstrap before validating the unknown request")
	}
}

// mustStartGatedThenClose starts a single gated attempt, confirms it
// reaches core.RunWaitingApproval (real DBOS PENDING at tdbos.Recv), and
// closes its Engine, leaving its workflow PENDING under an executor
// exclusive to it.
func mustStartGatedThenClose(t *testing.T, root string, store core.Store, exec core.Executor, runName string) (core.Run, core.Attempt) {
	t.Helper()
	eng := mustOpenEngine(t, root, store, exec, "")
	run := createRun(t, store, runName)
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	if err := eng.Start(context.Background(), run.ID, attempt, "approval"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if got := getRun(t, store, run.ID).State; got != core.RunWaitingApproval {
		t.Fatalf("run state after Start = %q, want %q", got, core.RunWaitingApproval)
	}
	if err := eng.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	return run, attempt
}

// mustStartTwoGatedOnOneEngineThenClose starts attemptA then attemptB on
// the SAME fresh Engine, so their real DBOS workflows share one
// executor ID (an inseparable group once it dies), then closes it.
func mustStartTwoGatedOnOneEngineThenClose(t *testing.T, root string, store core.Store, exec core.Executor, nameA, nameB string) (runA core.Run, attemptA core.Attempt, runB core.Run, attemptB core.Attempt) {
	t.Helper()
	eng := mustOpenEngine(t, root, store, exec, "")
	runA = createRun(t, store, nameA)
	attemptA = core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	if err := eng.Start(context.Background(), runA.ID, attemptA, "approval"); err != nil {
		t.Fatalf("Start A: %v", err)
	}
	runB = createRun(t, store, nameB)
	attemptB = core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	if err := eng.Start(context.Background(), runB.ID, attemptB, "approval"); err != nil {
		t.Fatalf("Start B: %v", err)
	}
	if err := eng.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	return runA, attemptA, runB, attemptB
}

// mustStartTwoGatedOnDistinctEnginesThenClose starts attemptA, then
// attemptB on a second Engine opened while the first is still alive --
// so that Engine's own generic bootstrap (which opportunistically
// recovers any dead executor home-wide) finds A's executor still live
// and leaves it alone -- then closes both, leaving A and B PENDING
// under two genuinely distinct, independently dead executors.
func mustStartTwoGatedOnDistinctEnginesThenClose(t *testing.T, root string, store core.Store, exec core.Executor, nameA, nameB string) (runA core.Run, attemptA core.Attempt, runB core.Run, attemptB core.Attempt) {
	t.Helper()
	engA := mustOpenEngine(t, root, store, exec, "A")
	runA = createRun(t, store, nameA)
	attemptA = core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	if err := engA.Start(context.Background(), runA.ID, attemptA, "approval"); err != nil {
		t.Fatalf("Start A: %v", err)
	}

	engB := mustOpenEngine(t, root, store, exec, "B")
	runB = createRun(t, store, nameB)
	attemptB = core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	if err := engB.Start(context.Background(), runB.ID, attemptB, "approval"); err != nil {
		t.Fatalf("Start B: %v", err)
	}

	if err := engA.Close(); err != nil {
		t.Fatalf("Close A: %v", err)
	}
	if err := engB.Close(); err != nil {
		t.Fatalf("Close B: %v", err)
	}
	return runA, attemptA, runB, attemptB
}

// workflowStatus reads attemptID's raw DBOS workflow_status column.
func workflowStatus(t *testing.T, root, attemptID string) string {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(root, "onrise.db"))
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer func() { _ = db.Close() }()
	var status string
	if err := db.QueryRowContext(context.Background(), "SELECT status FROM workflow_status WHERE workflow_uuid = ?", attemptID).Scan(&status); err != nil {
		t.Fatalf("query workflow_status(%s): %v", attemptID, err)
	}
	return status
}

// TestRecoverAttempt_ExclusiveInactiveExecutor_RecoversAndMakesProgress
// proves pass 1 review item (2)'s positive half over real DBOS: A's
// executor dies with the first Engine and owns no other PENDING
// workflow. RecoverAttempt alone -- no whole-home Recover -- claims and
// recovers it; A makes real progress to core.RunSucceeded.
func TestRecoverAttempt_ExclusiveInactiveExecutor_RecoversAndMakesProgress(t *testing.T) {
	root, store := openRootedStore(t)
	exec := &countedExecutor{}
	run, attempt := mustStartGatedThenClose(t, root, store, exec, "recover-attempt-exclusive-executor")

	second := mustOpenEngine(t, root, store, exec, "second")
	t.Cleanup(func() { _ = second.Close() })

	if err := second.RecoverAttempt(context.Background(), run.ID, string(attempt.ID)); err != nil {
		t.Fatalf("RecoverAttempt: %v", err)
	}
	if err := second.Send(context.Background(), run.ID, "approval", string(attempt.ID), "alice", true); err != nil {
		t.Fatalf("Send: %v", err)
	}
	pollUntil(t, core.RunSucceeded, func() core.RunState { return getRun(t, store, run.ID).State })
}

// TestRecoverAttempt_SharedInactiveExecutor_FailsClosedWithoutMutatingB
// proves pass 1 review item (2)'s negative half: A and B share one dead,
// inseparable executor. RecoverAttempt(A) must fail closed with
// ErrAttemptRecoverySharedExecutor rather than recovering the whole
// executor (which would also replay B): neither row moves off PENDING,
// neither run's state changes.
func TestRecoverAttempt_SharedInactiveExecutor_FailsClosedWithoutMutatingB(t *testing.T) {
	root, store := openRootedStore(t)
	exec := &countedExecutor{}
	runA, attemptA, runB, attemptB := mustStartTwoGatedOnOneEngineThenClose(t, root, store, exec, "recover-attempt-shared-executor-a", "recover-attempt-shared-executor-b")

	second := mustOpenEngine(t, root, store, exec, "second")
	t.Cleanup(func() { _ = second.Close() })

	err := second.RecoverAttempt(context.Background(), runA.ID, string(attemptA.ID))
	if !errors.Is(err, engine.ErrAttemptRecoverySharedExecutor) {
		t.Fatalf("RecoverAttempt = %v, want ErrAttemptRecoverySharedExecutor", err)
	}
	for _, id := range []string{string(attemptA.ID), string(attemptB.ID)} {
		if status := workflowStatus(t, root, id); status != "PENDING" {
			t.Fatalf("workflow %s status = %q, want untouched PENDING", id, status)
		}
	}
	if got := getRun(t, store, runA.ID).State; got != core.RunWaitingApproval {
		t.Fatalf("run A state = %q, want unchanged %q", got, core.RunWaitingApproval)
	}
	if got := getRun(t, store, runB.ID).State; got != core.RunWaitingApproval {
		t.Fatalf("run B state = %q, want unchanged %q (must not be affected by A's failed recovery)", got, core.RunWaitingApproval)
	}
}

// TestRecoverAttempt_SequentialCallsOnOneEngine_BothMakeProgress proves
// pass 2 review item (1): A and B have real PENDING workflows under two
// DISTINCT dead executors. RecoverAttempt(A) then RecoverAttempt(B) on
// the SAME Engine must each independently claim and recover their own
// executor -- not return nil for B while leaving it stuck PENDING under
// its own unclaimed executor, which caching the claim/recovery inside
// launchOnce's one-shot body did. Both must reach core.RunSucceeded.
func TestRecoverAttempt_SequentialCallsOnOneEngine_BothMakeProgress(t *testing.T) {
	root, store := openRootedStore(t)
	exec := &countedExecutor{}
	runA, attemptA, runB, attemptB := mustStartTwoGatedOnDistinctEnginesThenClose(t, root, store, exec, "recover-attempt-sequential-a", "recover-attempt-sequential-b")

	second := mustOpenEngine(t, root, store, exec, "second")
	t.Cleanup(func() { _ = second.Close() })

	if err := second.RecoverAttempt(context.Background(), runA.ID, string(attemptA.ID)); err != nil {
		t.Fatalf("RecoverAttempt(A): %v", err)
	}
	if err := second.RecoverAttempt(context.Background(), runB.ID, string(attemptB.ID)); err != nil {
		t.Fatalf("RecoverAttempt(B): %v", err)
	}

	if err := second.Send(context.Background(), runA.ID, "approval", string(attemptA.ID), "alice", true); err != nil {
		t.Fatalf("Send(A): %v", err)
	}
	if err := second.Send(context.Background(), runB.ID, "approval", string(attemptB.ID), "alice", true); err != nil {
		t.Fatalf("Send(B): %v", err)
	}
	pollUntil(t, core.RunSucceeded, func() core.RunState { return getRun(t, store, runA.ID).State })
	pollUntil(t, core.RunSucceeded, func() core.RunState { return getRun(t, store, runB.ID).State })
}

// TestRecoverAttempt_SharedExecutorFailure_RetriesCleanlyAfterBCancels
// proves pass 2 review item (2): RecoverAttempt(A) first fails closed
// with ErrAttemptRecoverySharedExecutor (A and B share one dead
// executor) and must not cache that forever, nor abandon any claim it
// took for A. Cancelling B makes the executor separable again; a retry
// on the SAME Engine must re-evaluate from scratch and actually recover
// A (status moves off PENDING) rather than replay the stale failure.
func TestRecoverAttempt_SharedExecutorFailure_RetriesCleanlyAfterBCancels(t *testing.T) {
	root, store := openRootedStore(t)
	exec := &countedExecutor{}
	runA, attemptA, runB, attemptB := mustStartTwoGatedOnOneEngineThenClose(t, root, store, exec, "recover-attempt-retry-a", "recover-attempt-retry-b")

	second := mustOpenEngine(t, root, store, exec, "second")
	t.Cleanup(func() { _ = second.Close() })

	if err := second.RecoverAttempt(context.Background(), runA.ID, string(attemptA.ID)); !errors.Is(err, engine.ErrAttemptRecoverySharedExecutor) {
		t.Fatalf("RecoverAttempt(A) first call = %v, want ErrAttemptRecoverySharedExecutor", err)
	}
	if status := workflowStatus(t, root, string(attemptA.ID)); status != "PENDING" {
		t.Fatalf("workflow A status after failed call = %q, want untouched PENDING", status)
	}

	waitingB := getRun(t, store, runB.ID)
	if err := second.Cancel(context.Background(), runB.ID, attemptB, waitingB.Version); err != nil {
		t.Fatalf("Cancel(B): %v", err)
	}
	if got := getRun(t, store, runB.ID).State; got != core.RunCancelled {
		t.Fatalf("run B state after Cancel = %q, want %q", got, core.RunCancelled)
	}

	if err := second.RecoverAttempt(context.Background(), runA.ID, string(attemptA.ID)); err != nil {
		t.Fatalf("RecoverAttempt(A) retry = %v, want nil (stale shared-executor failure must not be cached)", err)
	}
	if status := workflowStatus(t, root, string(attemptA.ID)); status == "PENDING" {
		t.Fatal("workflow A still PENDING after a successful retry: executor was never actually recovered")
	}
	if got := getRun(t, store, runA.ID).State; got != core.RunWaitingApproval {
		t.Fatalf("run A state after retry = %q, want unchanged %q", got, core.RunWaitingApproval)
	}
	if got := getRun(t, store, runB.ID).State; got != core.RunCancelled {
		t.Fatalf("run B state after A's retry = %q, want unchanged %q (A's retry must not touch B)", got, core.RunCancelled)
	}
}

// TestRecoverAttempt_UnrelatedLiveManagedClaim_DoesNotBlockEligibleAttempt
// proves pass 1 review item (3): managed attempt B's own executor-lock
// claim is held live by a separate, still-open Engine throughout this
// test. A fresh Engine recovering unrelated managed attempt A, whose own
// launch evidence proves safe replay, must not be blocked by B's
// independent claim: the old, whole-home claimPendingManaged would have
// failed this call outright the moment it tried (and failed) to claim
// B too. A reaches core.RunSucceeded; B's own claim and parked state are
// left exactly as engineLive put them.
func TestRecoverAttempt_UnrelatedLiveManagedClaim_DoesNotBlockEligibleAttempt(t *testing.T) {
	root, store := openRootedStore(t)

	runB := createRun(t, store, "recover-attempt-live-claim-b")
	attemptB := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	genB, err := ownership.BindGeneration(root, string(attemptB.ID))
	if err != nil {
		t.Fatal(err)
	}
	engineLive := mustOpenEngine(t, root, store, &countedExecutor{}, "live")
	t.Cleanup(func() { _ = engineLive.Close() })
	if err := engine.BindManagedAttemptForTest(context.Background(), engineLive, runB.ID, attemptB, genB); err != nil {
		t.Fatalf("bind B: %v", err)
	}
	// No ownership evidence for B: this leaves B parked at
	// needs_reconcile, but -- critically -- claims B's own
	// managed-executor lock live, in this still-open Engine, for the
	// rest of the test.
	if err := engineLive.Recover(context.Background()); err != nil {
		t.Fatalf("Recover (live, claims B): %v", err)
	}
	if got := getRun(t, store, runB.ID).State; got != core.RunNeedsReconcile {
		t.Fatalf("run B state = %q, want %q", got, core.RunNeedsReconcile)
	}

	runA := createRun(t, store, "recover-attempt-live-claim-a")
	attemptA := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	genA, err := ownership.BindGeneration(root, string(attemptA.ID))
	if err != nil {
		t.Fatal(err)
	}
	exec := &countedExecutor{}
	engineFresh := mustOpenEngine(t, root, store, exec, "fresh")
	t.Cleanup(func() { _ = engineFresh.Close() })
	if err := engine.BindManagedAttemptForTest(context.Background(), engineFresh, runA.ID, attemptA, genA); err != nil {
		t.Fatalf("bind A: %v", err)
	}
	reserveOwnershipEvidence(t, engineFresh, string(attemptA.ID), genA)

	if err := engineFresh.RecoverAttempt(context.Background(), runA.ID, string(attemptA.ID)); err != nil {
		t.Fatalf("RecoverAttempt(A) = %v, want nil (B's live claim must not block A)", err)
	}
	pollUntil(t, core.RunSucceeded, func() core.RunState { return getRun(t, store, runA.ID).State })
	if n := exec.calls.Load(); n != 1 {
		t.Fatalf("executor calls = %d, want 1", n)
	}

	if got := getRun(t, store, runB.ID).State; got != core.RunNeedsReconcile {
		t.Fatalf("run B state = %q, want unchanged %q", got, core.RunNeedsReconcile)
	}
}

// TestRecoverAttempt_ManagedUnadmittedPendingApproval_NeverDeliversDecision
// proves pass 1 review item (4): a managed attempt admitted (here,
// forced, exactly as startParkedForAdmission's own existing sibling
// tests already do) and run in an earlier process reaches
// core.RunWaitingApproval and has a decision reserved there (Send's own
// admission guard requires admission before ever reserving one, so this
// is exactly how such a row arises) -- but a fresh process's admitted
// map starts empty, and this attempt's generation was never bound via
// ownership.BindGeneration at all, so proveManagedLaunches's own
// ownership.ReserveGeneration call reports it fresh and never re-admits
// it. A real DBOS workflow already exists, parked at tdbos.Recv -- so,
// unlike the "missing workflow" case, nothing here ever reaches
// tdbos.RetrieveWorkflow's ErrNonExistentWorkflow branch. RecoverAttempt
// must still never call deliverAndMarkDecision: the reserved decision
// stays exactly undelivered (zero DBOS notifications), the step never
// re-runs, and the run parks at needs_reconcile.
func TestRecoverAttempt_ManagedUnadmittedPendingApproval_NeverDeliversDecision(t *testing.T) {
	root, first, store, run, attempt, exec1, startErr := startParkedForAdmission(t, "recover-attempt-managed-pending-approval", "approval")

	engine.ForceAdmitManagedAttemptForTest(first, string(attempt.ID), 33)
	select {
	case err := <-startErr:
		if err != nil {
			t.Fatalf("Start after admission: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Start never resumed after admission")
	}
	if n := exec1.calls.Load(); n != 1 {
		t.Fatalf("executor calls after admission = %d, want 1", n)
	}
	if got := getRun(t, store, run.ID).State; got != core.RunWaitingApproval {
		t.Fatalf("run state after admission = %q, want %q", got, core.RunWaitingApproval)
	}
	// Reserve a decision exactly as Send would -- its own guard requires
	// admission first, which this process just forced -- but never
	// deliver it: the crash gap fix round 4, issue 3 documents.
	if _, err := engine.ReserveDecisionForTest(context.Background(), first, string(attempt.ID), "alice", true); err != nil {
		t.Fatalf("ReserveDecisionForTest: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("Close (first): %v", err)
	}

	exec2 := &countedExecutor{}
	second := mustOpenEngine(t, root, store, exec2, "second")
	t.Cleanup(func() { _ = second.Close() })

	if err := second.RecoverAttempt(context.Background(), run.ID, string(attempt.ID)); err != nil {
		t.Fatalf("RecoverAttempt: %v", err)
	}
	if n := exec2.calls.Load(); n != 0 {
		t.Fatalf("executor calls on second instance = %d, want 0 (no re-execution of an unresolved managed attempt)", n)
	}
	if n, cerr := engine.CountApprovalNotificationsForTest(context.Background(), second, string(attempt.ID)); cerr != nil || n != 0 {
		t.Fatalf("approval notifications = %d err=%v, want 0 (never delivered to an unresolved managed attempt)", n, cerr)
	}
	if _, _, decided, derr := engine.DecidedDecisionForTest(context.Background(), second, string(attempt.ID)); derr != nil || !decided {
		t.Fatalf("decision decided=%v err=%v, want the original reservation still present", decided, derr)
	}
	if got := getRun(t, store, run.ID).State; got != core.RunNeedsReconcile {
		t.Fatalf("run state = %q, want %q", got, core.RunNeedsReconcile)
	}
}

// N concurrent claims for one managed attempt must report exactly one
// freshlyClaimed=true (the atomic check-and-set fix); -race also
// catches any unsynchronized access.
func TestClaimPendingManagedFor_ConcurrentCallsForSameAttempt_ExactlyOneFresh(t *testing.T) {
	root, store := openRootedStore(t)
	eng := mustOpenEngine(t, root, store, &countedExecutor{}, "")
	t.Cleanup(func() { _ = eng.Close() })

	run := createRun(t, store, "recover-attempt-concurrent-claim")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	if err := engine.BindManagedAttemptForTest(context.Background(), eng, run.ID, attempt, 7); err != nil {
		t.Fatalf("BindManagedAttemptForTest: %v", err)
	}

	const n = 20
	start := make(chan struct{})
	var wg sync.WaitGroup
	var freshCount, errCount atomic.Int64
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			fresh, err := engine.ClaimPendingManagedForTest(context.Background(), eng, string(attempt.ID))
			if err != nil {
				errCount.Add(1)
				return
			}
			if fresh {
				freshCount.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()

	if got := freshCount.Load(); got != 1 {
		t.Fatalf("freshlyClaimed count = %d across %d concurrent callers, want exactly 1", got, n)
	}
	if got := errCount.Load(); got != 0 {
		t.Fatalf("claim errors = %d, want 0 (the lock is this Engine's own)", got)
	}
	if !engine.HasManagedClaimForTest(eng, string(attempt.ID)) {
		t.Fatal("managed claim not held after the concurrent claims")
	}
}

// RecoverAttempt(A) must not itself claim unrelated managed B; a later
// Recover on the same Engine must still claim B, prove it and dispatch
// it to success.
func TestRecoverAttempt_ThenRecover_StillClaimsEligibleManagedAttempt(t *testing.T) {
	root, store := openRootedStore(t)
	exec := &countedExecutor{}
	runA, attemptA := mustStartGatedThenClose(t, root, store, exec, "recover-attempt-sweep-a")

	runB := createRun(t, store, "recover-attempt-sweep-b")
	attemptB := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	generation, err := ownership.BindGeneration(root, string(attemptB.ID))
	if err != nil {
		t.Fatal(err)
	}

	second := mustOpenEngine(t, root, store, exec, "second")
	t.Cleanup(func() { _ = second.Close() })
	if err := engine.BindManagedAttemptForTest(context.Background(), second, runB.ID, attemptB, generation); err != nil {
		t.Fatalf("bind B: %v", err)
	}
	reserveOwnershipEvidence(t, second, string(attemptB.ID), generation)

	if err := second.RecoverAttempt(context.Background(), runA.ID, string(attemptA.ID)); err != nil {
		t.Fatalf("RecoverAttempt(A): %v", err)
	}
	if engine.HasManagedClaimForTest(second, string(attemptB.ID)) {
		t.Fatal("RecoverAttempt(A) must not itself claim an unrelated managed attempt")
	}

	if err := second.Recover(context.Background()); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	pollUntil(t, core.RunSucceeded, func() core.RunState { return getRun(t, store, runB.ID).State })
}

// After RecoverAttempt(A), WaitForEvent(B) for an unrelated attempt
// whose workflow is PENDING under its own dead executor must still
// run the sweep and recover it, not time out.
func TestRecoverAttempt_ThenWaitForEvent_StillRecoversPendingAttempt(t *testing.T) {
	root, store := openRootedStore(t)
	exec := &countedExecutor{}
	runA, attemptA, runB, attemptB := mustStartTwoGatedOnDistinctEnginesThenClose(t, root, store, exec, "recover-attempt-sweep-wait-a", "recover-attempt-sweep-wait-b")

	second := mustOpenEngine(t, root, store, exec, "second")
	t.Cleanup(func() { _ = second.Close() })

	if err := second.RecoverAttempt(context.Background(), runA.ID, string(attemptA.ID)); err != nil {
		t.Fatalf("RecoverAttempt(A): %v", err)
	}
	if err := second.WaitForEvent(context.Background(), runB.ID, string(attemptB.ID)); err != nil {
		t.Fatalf("WaitForEvent(B) = %v, want nil (the generic sweep must still recover B's dead executor)", err)
	}
	// B's workflow checkpoints PENDING again once resumed and re-waiting
	// at Recv -- that status alone does not prove recovery happened, so
	// the real proof is that a decision delivered now actually resolves
	// the run, which only a resumed (not still-orphaned) workflow does.
	if err := second.Send(context.Background(), runB.ID, "approval", string(attemptB.ID), "alice", true); err != nil {
		t.Fatalf("Send(B): %v", err)
	}
	pollUntil(t, core.RunSucceeded, func() core.RunState { return getRun(t, store, runB.ID).State })
}
