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

// mustOpenEngine opens an Engine or fails the test; label, if
// non-empty, tells multiple opens in one test apart.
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

// bindManagedAttempt binds attempt as a managed row on eng, collapsing
// the BindGeneration+BindManagedAttemptForTest pair repeated below.
func bindManagedAttempt(t *testing.T, root string, eng *engine.Engine, runID string, attempt core.Attempt) uint64 {
	t.Helper()
	generation, err := ownership.BindGeneration(root, string(attempt.ID))
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.BindManagedAttemptForTest(context.Background(), eng, runID, attempt, generation); err != nil {
		t.Fatalf("BindManagedAttemptForTest: %v", err)
	}
	return generation
}

// RecoverAttempt's positive restart case: A and B both crashed between
// Start's bookkeeping write and its RunWorkflow call. A fresh process
// that knows only A calls RecoverAttempt for A alone; A resumes to
// completion, B is left untouched -- proving RecoverAttempt never
// "dispatches B through A".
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

// A runID that does not match attemptID's own bookkeeping is rejected
// before any mutation, including the missing-workflow dispatch.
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

// An attempt ID with no bookkeeping row or core.Store intent has nothing to recover.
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

// A managed attempt whose launch evidence never crossed authorization
// is admitted and dispatched by RecoverAttempt alone, no Recover call.
func TestRecoverAttempt_ManagedOwnershipProvesSafeReplay(t *testing.T) {
	root, store := openRootedStore(t)
	run := createRun(t, store, "recover-attempt-managed-fenced")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}

	exec := &countedExecutor{}
	eng := mustOpenEngine(t, root, store, exec, "")
	t.Cleanup(func() { _ = eng.Close() })

	generation := bindManagedAttempt(t, root, eng, run.ID, attempt)
	reserveOwnershipEvidence(t, eng, string(attempt.ID), generation)

	if err := eng.RecoverAttempt(context.Background(), run.ID, string(attempt.ID)); err != nil {
		t.Fatalf("RecoverAttempt: %v", err)
	}
	pollUntil(t, core.RunSucceeded, func() core.RunState { return getRun(t, store, run.ID).State })
	if n := exec.calls.Load(); n != 1 {
		t.Fatalf("executor calls = %d, want 1 (ownership proved safe replay)", n)
	}
}

// Launch evidence that crossed authorization cannot be proven safe to
// replay, so RecoverAttempt parks at needs_reconcile without
// admitting, dispatching or signalling it.
func TestRecoverAttempt_ManagedOwnershipUnresolved_ParksWithoutDispatch(t *testing.T) {
	root, store := openRootedStore(t)
	run := createRun(t, store, "recover-attempt-managed-running")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}

	exec := &countedExecutor{}
	eng := mustOpenEngine(t, root, store, exec, "")
	t.Cleanup(func() { _ = eng.Close() })

	generation := bindManagedAttempt(t, root, eng, run.ID, attempt)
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

// The redelivery path stays scoped: A has a decision reserved but
// never confirmed delivered; B, on a different run, has its own.
// RecoverAttempt(A) redelivers A's decision and leaves B's reservation
// exactly as undelivered as it found it.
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

// A mismatched runID for an existing attempt row must be rejected
// before RecoverAttempt ever triggers this Engine's one-time DBOS
// bootstrap: the observation hook is never even reached.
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

// startGated starts a single gated attempt on eng, collapsing the
// createRun+attempt+Start triple the fixtures below each repeat.
func startGated(t *testing.T, store core.Store, eng *engine.Engine, name string) (core.Run, core.Attempt) {
	t.Helper()
	run := createRun(t, store, name)
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	if err := eng.Start(context.Background(), run.ID, attempt, "approval"); err != nil {
		t.Fatalf("Start %s: %v", name, err)
	}
	return run, attempt
}

// mustStartGatedThenClose starts a single gated attempt, confirms it
// reaches core.RunWaitingApproval (real DBOS PENDING at tdbos.Recv), and
// closes its Engine, leaving its workflow PENDING under an executor
// exclusive to it.
func mustStartGatedThenClose(t *testing.T, root string, store core.Store, exec core.Executor, runName string) (core.Run, core.Attempt) {
	t.Helper()
	eng := mustOpenEngine(t, root, store, exec, "")
	run, attempt := startGated(t, store, eng, runName)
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
	runA, attemptA = startGated(t, store, eng, nameA)
	runB, attemptB = startGated(t, store, eng, nameB)
	if err := eng.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	return runA, attemptA, runB, attemptB
}

// mustStartTwoGatedOnDistinctEnginesThenClose starts attemptB on a
// second Engine opened while the first (A's) is still alive, so its
// own sweep finds A's executor live and leaves it alone, then closes
// both -- A and B end up PENDING under two distinct dead executors.
func mustStartTwoGatedOnDistinctEnginesThenClose(t *testing.T, root string, store core.Store, exec core.Executor, nameA, nameB string) (runA core.Run, attemptA core.Attempt, runB core.Run, attemptB core.Attempt) {
	t.Helper()
	engA := mustOpenEngine(t, root, store, exec, "A")
	runA, attemptA = startGated(t, store, engA, nameA)

	engB := mustOpenEngine(t, root, store, exec, "B")
	runB, attemptB = startGated(t, store, engB, nameB)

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

// A's executor dies with the first Engine and owns no other PENDING
// workflow. RecoverAttempt alone, no Recover, claims and recovers it;
// A reaches core.RunSucceeded.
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

// A and B share one dead, inseparable executor. RecoverAttempt(A) must
// fail closed with ErrAttemptRecoverySharedExecutor rather than
// recovering the whole executor (which would also replay B).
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

// A and B have real PENDING workflows under two distinct dead
// executors. RecoverAttempt(A) then RecoverAttempt(B) on the SAME
// Engine must each independently claim and recover their own
// executor, not leave B stuck PENDING because the first call cached
// the claim/recovery inside launchOnce. Both reach core.RunSucceeded.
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

// RecoverAttempt(A) first fails closed with ErrAttemptRecoverySharedExecutor
// (A and B share one dead executor) and must not cache that forever,
// nor abandon any claim it took for A. Cancelling B makes the executor
// separable again; a retry on the SAME Engine must re-evaluate from
// scratch and actually recover A, not replay the stale failure.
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

// Managed attempt B's executor-lock claim is held live by a separate,
// still-open Engine. A fresh Engine recovering unrelated managed A,
// whose launch evidence proves safe replay, must not be blocked by
// B's independent claim. A reaches core.RunSucceeded; B's claim and
// parked state are left exactly as engineLive put them.
func TestRecoverAttempt_UnrelatedLiveManagedClaim_DoesNotBlockEligibleAttempt(t *testing.T) {
	root, store := openRootedStore(t)

	runB := createRun(t, store, "recover-attempt-live-claim-b")
	attemptB := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	engineLive := mustOpenEngine(t, root, store, &countedExecutor{}, "live")
	t.Cleanup(func() { _ = engineLive.Close() })
	bindManagedAttempt(t, root, engineLive, runB.ID, attemptB)
	// No ownership evidence for B: parks it at needs_reconcile but
	// claims its managed-executor lock live for the rest of the test.
	if err := engineLive.Recover(context.Background()); err != nil {
		t.Fatalf("Recover (live, claims B): %v", err)
	}
	if got := getRun(t, store, runB.ID).State; got != core.RunNeedsReconcile {
		t.Fatalf("run B state = %q, want %q", got, core.RunNeedsReconcile)
	}

	runA := createRun(t, store, "recover-attempt-live-claim-a")
	attemptA := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	exec := &countedExecutor{}
	engineFresh := mustOpenEngine(t, root, store, exec, "fresh")
	t.Cleanup(func() { _ = engineFresh.Close() })
	genA := bindManagedAttempt(t, root, engineFresh, runA.ID, attemptA)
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

// A managed attempt admitted (forced) and run in an earlier process
// reaches core.RunWaitingApproval with a decision reserved there, but a
// fresh process's admitted map starts empty and its generation was
// never bound, so proveManagedLaunches never re-admits it. A real
// workflow already exists, parked at tdbos.Recv. RecoverAttempt must
// still never deliver the reserved decision: it stays undelivered and
// the run parks at needs_reconcile.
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

	second := mustOpenEngine(t, root, store, exec, "second")
	t.Cleanup(func() { _ = second.Close() })
	generation := bindManagedAttempt(t, root, second, runB.ID, attemptB)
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
	// B re-checkpoints PENDING at Recv once resumed, so the real proof
	// is that a decision now actually resolves the run.
	if err := second.Send(context.Background(), runB.ID, "approval", string(attemptB.ID), "alice", true); err != nil {
		t.Fatalf("Send(B): %v", err)
	}
	pollUntil(t, core.RunSucceeded, func() core.RunState { return getRun(t, store, runB.ID).State })
}

// A concurrent RecoverAttempt(A) must block entirely while another one
// for the SAME attempt holds the per-attempt recovery lock, so a
// failing caller's release can never land in the middle of a
// concurrent caller's in-flight or completed success. Managed A and B
// start inseparable; B cancelling makes A eligible.
func TestRecoverAttempt_ConcurrentCallsForSameAttempt_SerializeClaimAndRelease(t *testing.T) {
	root, store := openRootedStore(t)
	exec := &countedExecutor{}
	runA, attemptA, runB, attemptB := mustStartTwoGatedOnOneEngineThenClose(t, root, store, exec, "recover-attempt-concurrent-a", "recover-attempt-concurrent-b")

	second := mustOpenEngine(t, root, store, exec, "second")
	t.Cleanup(func() { _ = second.Close() })
	if err := engine.MarkManagedForTest(context.Background(), second, string(attemptA.ID), 13); err != nil {
		t.Fatalf("MarkManagedForTest: %v", err)
	}

	locked := make(chan struct{})
	resume := make(chan struct{})
	var once sync.Once
	engine.SetAttemptRecoveryLockedHookForTest(second, func(id string) {
		if id == string(attemptA.ID) {
			once.Do(func() { close(locked) })
			<-resume
		}
	})

	firstErr := make(chan error, 1)
	go func() { firstErr <- second.RecoverAttempt(context.Background(), runA.ID, string(attemptA.ID)) }()

	<-locked
	if engine.TryLockAttemptRecoveryForTest(second, string(attemptA.ID)) {
		t.Fatal("a second caller could lock A's recovery while the first still holds it")
	}

	secondDone := make(chan error, 1)
	go func() { secondDone <- second.RecoverAttempt(context.Background(), runA.ID, string(attemptA.ID)) }()
	select {
	case early := <-secondDone:
		t.Fatalf("concurrent RecoverAttempt(A) = %v, returned before the first caller released the per-attempt lock", early)
	case <-time.After(200 * time.Millisecond):
	}

	close(resume)
	if err := <-firstErr; !errors.Is(err, engine.ErrAttemptRecoverySharedExecutor) {
		t.Fatalf("first RecoverAttempt(A) = %v, want ErrAttemptRecoverySharedExecutor", err)
	}
	if err := <-secondDone; !errors.Is(err, engine.ErrAttemptRecoverySharedExecutor) {
		t.Fatalf("second RecoverAttempt(A) = %v, want ErrAttemptRecoverySharedExecutor", err)
	}
	if engine.HasManagedClaimForTest(second, string(attemptA.ID)) {
		t.Fatal("A's claim left held after both concurrent callers failed closed")
	}

	waitingB := getRun(t, store, runB.ID)
	if err := second.Cancel(context.Background(), runB.ID, attemptB, waitingB.Version); err != nil {
		t.Fatalf("Cancel(B): %v", err)
	}
	if err := second.RecoverAttempt(context.Background(), runA.ID, string(attemptA.ID)); err != nil {
		t.Fatalf("RecoverAttempt(A) after B cancels: %v", err)
	}
	if status := workflowStatus(t, root, string(attemptA.ID)); status == "PENDING" {
		t.Fatal("workflow A still PENDING after a successful retry: executor was never actually recovered")
	}
	if !engine.HasManagedClaimForTest(second, string(attemptA.ID)) {
		t.Fatal("A's claim must still be held by the engine that recovered it")
	}

	third := mustOpenEngine(t, root, store, exec, "third")
	t.Cleanup(func() { _ = third.Close() })
	if fresh, cerr := engine.ClaimPendingManagedForTest(context.Background(), third, string(attemptA.ID)); cerr == nil && fresh {
		t.Fatal("a competing engine claimed A while the successful engine still holds it")
	}
}

// WaitForEvent must register its waiter before its own generic sweep
// can resume B's dead executor straight to an approval signal: pausing
// the signal (via the existing test-only hooks) right as it fires and
// checking registration at that exact instant proves this regardless
// of whether the resume happens synchronously or on a later goroutine.
func TestRecoverAttempt_WaitForEventRegistersBeforeGenericSweepCanSignal(t *testing.T) {
	root, store := openRootedStore(t)
	run, attempt := startManagedMidFlight(t, root, store, "waitforevent-register-before-sweep")

	second, err := engine.Open(context.Background(), root, store, &countedExecutor{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = second.Close() })

	var registered atomic.Bool
	arrived := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	releaseSignal := func() { once.Do(func() { close(release) }) }
	defer releaseSignal()

	engine.SetWaitRegisteredHookForTest(second, func(id string) {
		if id == string(attempt.ID) {
			registered.Store(true)
		}
	})
	engine.SetWaitSignalHookForTest(second, func(id string, waiting bool) {
		if id == string(attempt.ID) && waiting {
			close(arrived)
			<-release
		}
	})

	result := make(chan error, 1)
	go func() { result <- second.WaitForEvent(context.Background(), run.ID, string(attempt.ID)) }()

	select {
	case <-arrived:
	case <-time.After(5 * time.Second):
		t.Fatal("the generic sweep never resumed B to its approval checkpoint")
	}
	if !registered.Load() {
		t.Fatal("B's checkpoint signalled before WaitForEvent registered its waiter: the signal would have been dropped")
	}
	releaseSignal()

	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("WaitForEvent = %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("WaitForEvent did not return after the signal was released")
	}
}
