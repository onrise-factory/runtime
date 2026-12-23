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
)

// mustOpenEngine opens an Engine; label disambiguates multiple opens.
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

// mustOpenEngineT is mustOpenEngine, closed via t.Cleanup.
func mustOpenEngineT(t *testing.T, root string, store core.Store, exec core.Executor, label string) *engine.Engine {
	t.Helper()
	eng := mustOpenEngine(t, root, store, exec, label)
	t.Cleanup(func() { _ = eng.Close() })
	return eng
}

// newAttempt creates runName with a fresh core.Attempt.
func newAttempt(t *testing.T, store core.Store, runName string) (core.Run, core.Attempt) {
	t.Helper()
	return createRun(t, store, runName), core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
}

// bindManagedAttempt binds attempt as a managed row on eng.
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

// recordUnfinishedAttempt mirrors Start's bookkeeping write without ever dispatching a workflow.
func recordUnfinishedAttempt(t *testing.T, store core.Store, eng *engine.Engine, runName string) (core.Run, core.Attempt) {
	t.Helper()
	run, attempt := newAttempt(t, store, runName)
	if err := store.WithTx(context.Background(), func(tx core.StoreTx) error {
		return tx.RecordAttemptIntent(context.Background(), run.ID, attempt)
	}); err != nil {
		t.Fatalf("RecordAttemptIntent: %v", err)
	}
	if err := engine.RecordIntentOnlyAttemptForTest(eng, run.ID, attempt); err != nil {
		t.Fatalf("record intent-only attempt: %v", err)
	}
	return run, attempt
}

// requireRunState fails the test, with msg's context if non-empty, if runID's state isn't want.
func requireRunState(t *testing.T, store core.Store, runID string, want core.RunState, msg string) {
	t.Helper()
	if got := getRun(t, store, runID).State; got != want {
		if msg == "" {
			t.Fatalf("run state = %q, want %q", got, want)
		}
		t.Fatalf("%s: run state = %q, want %q", msg, got, want)
	}
}

// requireExecCalls fails the test, with msg's context, if exec's call count isn't want.
func requireExecCalls(t *testing.T, exec *countedExecutor, want int32, msg string) {
	t.Helper()
	if n := exec.calls.Load(); n != want {
		t.Fatalf("%s: executor calls = %d, want %d", msg, n, want)
	}
}

// A and B both crashed before RunWorkflow; recovering A alone must never dispatch B too.
func TestRecoverAttempt_IntentWithoutWorkflow_ResumesOnlyNamedAttempt(t *testing.T) {
	root, store := openRootedStore(t)
	exec := &countedExecutor{}

	setup := mustOpenEngine(t, root, store, exec, "setup")
	runA, attemptA := recordUnfinishedAttempt(t, store, setup, "recover-attempt-a")
	runB, _ := recordUnfinishedAttempt(t, store, setup, "recover-attempt-b")
	if err := setup.Close(); err != nil {
		t.Fatalf("Close (setup): %v", err)
	}

	resumed := mustOpenEngineT(t, root, store, exec, "resumed")
	if err := resumed.RecoverAttempt(context.Background(), runA.ID, string(attemptA.ID)); err != nil {
		t.Fatalf("RecoverAttempt: %v", err)
	}
	pollUntil(t, core.RunSucceeded, func() core.RunState { return getRun(t, store, runA.ID).State })

	requireRunState(t, store, runB.ID, core.RunQueued, "unrelated run B (RecoverAttempt(A) must not touch B)")
	requireExecCalls(t, exec, 1, "only A's step ran")
}

// A mismatched runID is rejected before any mutation or DBOS bootstrap.
func TestRecoverAttempt_RunMismatch_FailsClosedWithoutMutation(t *testing.T) {
	root, store := openRootedStore(t)
	exec := &countedExecutor{}
	eng := mustOpenEngineT(t, root, store, exec, "")
	launchAttempted := false
	engine.SetLaunchAttemptHookForTest(eng, func() { launchAttempted = true })
	run, attempt := recordUnfinishedAttempt(t, store, eng, "recover-attempt-mismatch")
	err := eng.RecoverAttempt(context.Background(), "some-other-run", string(attempt.ID))
	if !errors.Is(err, engine.ErrAttemptRunMismatch) {
		t.Fatalf("RecoverAttempt = %v, want ErrAttemptRunMismatch", err)
	}
	requireRunState(t, store, run.ID, core.RunQueued, "mismatch must not mutate")
	requireExecCalls(t, exec, 0, "mismatch must never dispatch")
	if launchAttempted {
		t.Fatal("RecoverAttempt triggered the DBOS bootstrap before validating the mismatched request")
	}
}

// An unknown attempt has nothing to recover, and must not trigger the DBOS bootstrap either.
func TestRecoverAttempt_UnknownAttempt_FailsClosed(t *testing.T) {
	root, store := openRootedStore(t)
	eng := mustOpenEngineT(t, root, store, &countedExecutor{}, "")
	launchAttempted := false
	engine.SetLaunchAttemptHookForTest(eng, func() { launchAttempted = true })
	run := createRun(t, store, "recover-attempt-unknown")
	err := eng.RecoverAttempt(context.Background(), run.ID, string(core.NewAttemptID()))
	if !errors.Is(err, engine.ErrAttemptUnknown) {
		t.Fatalf("RecoverAttempt = %v, want ErrAttemptUnknown", err)
	}
	if launchAttempted {
		t.Fatal("RecoverAttempt triggered the DBOS bootstrap before validating the unknown request")
	}
}

// Launch evidence proven safe to replay: RecoverAttempt alone admits and dispatches it, no Recover call.
func TestRecoverAttempt_ManagedOwnershipProvesSafeReplay(t *testing.T) {
	root, store := openRootedStore(t)
	run, attempt := newAttempt(t, store, "recover-attempt-managed-fenced")
	exec := &countedExecutor{}
	eng := mustOpenEngineT(t, root, store, exec, "")

	generation := bindManagedAttempt(t, root, eng, run.ID, attempt)
	reserveOwnershipEvidence(t, eng, string(attempt.ID), generation)

	if err := eng.RecoverAttempt(context.Background(), run.ID, string(attempt.ID)); err != nil {
		t.Fatalf("RecoverAttempt: %v", err)
	}
	pollUntil(t, core.RunSucceeded, func() core.RunState { return getRun(t, store, run.ID).State })
	requireExecCalls(t, exec, 1, "ownership proved safe replay")
}

// Launch evidence not provably safe: RecoverAttempt parks at needs_reconcile without dispatching.
func TestRecoverAttempt_ManagedOwnershipUnresolved_ParksWithoutDispatch(t *testing.T) {
	root, store := openRootedStore(t)
	run, attempt := newAttempt(t, store, "recover-attempt-managed-running")
	exec := &countedExecutor{}
	eng := mustOpenEngineT(t, root, store, exec, "")

	generation := bindManagedAttempt(t, root, eng, run.ID, attempt)
	dir, record := reserveOwnershipEvidence(t, eng, string(attempt.ID), generation)
	if err := ownership.Launch(context.Background(), dir, record, func() (int, error) { return 424243, nil }); err != nil {
		t.Fatalf("ownership.Launch: %v", err)
	}

	if err := eng.RecoverAttempt(context.Background(), run.ID, string(attempt.ID)); err != nil {
		t.Fatalf("RecoverAttempt: %v", err)
	}
	requireExecCalls(t, exec, 0, "live/uncertain ownership must never be replayed")
	requireRunState(t, store, run.ID, core.RunNeedsReconcile, "")
}

// startGatedWithReservedDecision starts a gated attempt and reserves, but never delivers, a decision.
func startGatedWithReservedDecision(t *testing.T, store core.Store, eng *engine.Engine, runID string, attempt core.Attempt) {
	t.Helper()
	startErr := make(chan error, 1)
	go func() { startErr <- eng.Start(context.Background(), runID, attempt, "approval") }()
	pollUntil(t, core.RunWaitingApproval, func() core.RunState { return getRun(t, store, runID).State })
	if _, err := engine.ReserveDecisionForTest(context.Background(), eng, string(attempt.ID), "alice", true); err != nil {
		t.Fatalf("ReserveDecisionForTest: %v", err)
	}
	select {
	case err := <-startErr:
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Start never returned after reaching the approval wait")
	}
}

// A and B each have an undelivered decision; RecoverAttempt(A) must redeliver only A's.
func TestRecoverAttempt_PendingDecision_RedeliveredWithoutTouchingOtherRun(t *testing.T) {
	root, store := openRootedStore(t)
	exec := &countedExecutor{}
	eng := mustOpenEngineT(t, root, store, exec, "")

	runA, attemptA := newAttempt(t, store, "recover-attempt-decision-a")
	runB, attemptB := newAttempt(t, store, "recover-attempt-decision-b")
	startGatedWithReservedDecision(t, store, eng, runA.ID, attemptA)
	startGatedWithReservedDecision(t, store, eng, runB.ID, attemptB)

	if err := eng.RecoverAttempt(context.Background(), runA.ID, string(attemptA.ID)); err != nil {
		t.Fatalf("RecoverAttempt: %v", err)
	}
	pollUntil(t, core.RunSucceeded, func() core.RunState { return getRun(t, store, runA.ID).State })

	if _, _, ok, err := engine.DecidedDecisionForTest(context.Background(), eng, string(attemptB.ID)); err != nil || !ok {
		t.Fatalf("DecidedDecisionForTest(B) ok=%v err=%v, want a decision still reserved", ok, err)
	}
	requireRunState(t, store, runB.ID, core.RunWaitingApproval, "RecoverAttempt(A) must not redeliver B's decision")
}

// startGated starts a single gated attempt on eng.
func startGated(t *testing.T, store core.Store, eng *engine.Engine, name string) (core.Run, core.Attempt) {
	t.Helper()
	run, attempt := newAttempt(t, store, name)
	if err := eng.Start(context.Background(), run.ID, attempt, "approval"); err != nil {
		t.Fatalf("Start %s: %v", name, err)
	}
	return run, attempt
}

// mustStartGatedThenClose leaves a real PENDING workflow under an executor exclusive to it.
func mustStartGatedThenClose(t *testing.T, root string, store core.Store, exec core.Executor, runName string) (core.Run, core.Attempt) {
	t.Helper()
	eng := mustOpenEngine(t, root, store, exec, "")
	run, attempt := startGated(t, store, eng, runName)
	requireRunState(t, store, run.ID, core.RunWaitingApproval, "after Start")
	if err := eng.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	return run, attempt
}

// mustStartTwoGatedThenClose starts A then B gated, sharing one Engine if sameEngine or two distinct ones.
func mustStartTwoGatedThenClose(t *testing.T, root string, store core.Store, exec core.Executor, sameEngine bool, nameA, nameB string) (runA core.Run, attemptA core.Attempt, runB core.Run, attemptB core.Attempt) {
	t.Helper()
	engA := mustOpenEngine(t, root, store, exec, "A")
	engB := engA
	if !sameEngine {
		engB = mustOpenEngine(t, root, store, exec, "B")
	}
	runA, attemptA = startGated(t, store, engA, nameA)
	runB, attemptB = startGated(t, store, engB, nameB)
	if err := engA.Close(); err != nil {
		t.Fatalf("Close A: %v", err)
	}
	if !sameEngine {
		if err := engB.Close(); err != nil {
			t.Fatalf("Close B: %v", err)
		}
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

// A's executor dies exclusively; RecoverAttempt alone, no Recover, claims and recovers it to success.
func TestRecoverAttempt_ExclusiveInactiveExecutor_RecoversAndMakesProgress(t *testing.T) {
	root, store := openRootedStore(t)
	exec := &countedExecutor{}
	run, attempt := mustStartGatedThenClose(t, root, store, exec, "recover-attempt-exclusive-executor")

	second := mustOpenEngineT(t, root, store, exec, "second")
	if err := second.RecoverAttempt(context.Background(), run.ID, string(attempt.ID)); err != nil {
		t.Fatalf("RecoverAttempt: %v", err)
	}
	if err := second.Send(context.Background(), run.ID, "approval", string(attempt.ID), "alice", true); err != nil {
		t.Fatalf("Send: %v", err)
	}
	pollUntil(t, core.RunSucceeded, func() core.RunState { return getRun(t, store, run.ID).State })
}

// A and B share one dead, inseparable executor: RecoverAttempt(A) must fail closed, never replaying B too.
func TestRecoverAttempt_SharedInactiveExecutor_FailsClosedWithoutMutatingB(t *testing.T) {
	root, store := openRootedStore(t)
	exec := &countedExecutor{}
	runA, attemptA, runB, attemptB := mustStartTwoGatedThenClose(t, root, store, exec, true, "recover-attempt-shared-executor-a", "recover-attempt-shared-executor-b")

	second := mustOpenEngineT(t, root, store, exec, "second")
	err := second.RecoverAttempt(context.Background(), runA.ID, string(attemptA.ID))
	if !errors.Is(err, engine.ErrAttemptRecoverySharedExecutor) {
		t.Fatalf("RecoverAttempt = %v, want ErrAttemptRecoverySharedExecutor", err)
	}
	for _, id := range []string{string(attemptA.ID), string(attemptB.ID)} {
		if status := workflowStatus(t, root, id); status != "PENDING" {
			t.Fatalf("workflow %s status = %q, want untouched PENDING", id, status)
		}
	}
	requireRunState(t, store, runA.ID, core.RunWaitingApproval, "unchanged after failed recovery")
	requireRunState(t, store, runB.ID, core.RunWaitingApproval, "must not be affected by A's failed recovery")
}

// Recovering A then B on one Engine must not let launchOnce skip B's own claim/recovery.
func TestRecoverAttempt_SequentialCallsOnOneEngine_BothMakeProgress(t *testing.T) {
	root, store := openRootedStore(t)
	exec := &countedExecutor{}
	runA, attemptA, runB, attemptB := mustStartTwoGatedThenClose(t, root, store, exec, false, "recover-attempt-sequential-a", "recover-attempt-sequential-b")

	second := mustOpenEngineT(t, root, store, exec, "second")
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

// A shared-executor failure must not be cached forever; cancelling B frees the executor for a retry.
func TestRecoverAttempt_SharedExecutorFailure_RetriesCleanlyAfterBCancels(t *testing.T) {
	root, store := openRootedStore(t)
	exec := &countedExecutor{}
	runA, attemptA, runB, attemptB := mustStartTwoGatedThenClose(t, root, store, exec, true, "recover-attempt-retry-a", "recover-attempt-retry-b")

	second := mustOpenEngineT(t, root, store, exec, "second")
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
	requireRunState(t, store, runB.ID, core.RunCancelled, "after Cancel")

	if err := second.RecoverAttempt(context.Background(), runA.ID, string(attemptA.ID)); err != nil {
		t.Fatalf("RecoverAttempt(A) retry = %v, want nil (stale shared-executor failure must not be cached)", err)
	}
	if status := workflowStatus(t, root, string(attemptA.ID)); status == "PENDING" {
		t.Fatal("workflow A still PENDING after a successful retry: executor was never actually recovered")
	}
	requireRunState(t, store, runA.ID, core.RunWaitingApproval, "unchanged after retry")
	requireRunState(t, store, runB.ID, core.RunCancelled, "A's retry must not touch B")
}

// B's managed claim held live elsewhere must not block a fresh Engine recovering provably safe A.
func TestRecoverAttempt_UnrelatedLiveManagedClaim_DoesNotBlockEligibleAttempt(t *testing.T) {
	root, store := openRootedStore(t)

	runB, attemptB := newAttempt(t, store, "recover-attempt-live-claim-b")
	engineLive := mustOpenEngineT(t, root, store, &countedExecutor{}, "live")
	bindManagedAttempt(t, root, engineLive, runB.ID, attemptB)
	// No ownership evidence for B: parks it, but holds its claim live.
	if err := engineLive.Recover(context.Background()); err != nil {
		t.Fatalf("Recover (live, claims B): %v", err)
	}
	requireRunState(t, store, runB.ID, core.RunNeedsReconcile, "")

	runA, attemptA := newAttempt(t, store, "recover-attempt-live-claim-a")
	exec := &countedExecutor{}
	engineFresh := mustOpenEngineT(t, root, store, exec, "fresh")
	genA := bindManagedAttempt(t, root, engineFresh, runA.ID, attemptA)
	reserveOwnershipEvidence(t, engineFresh, string(attemptA.ID), genA)

	if err := engineFresh.RecoverAttempt(context.Background(), runA.ID, string(attemptA.ID)); err != nil {
		t.Fatalf("RecoverAttempt(A) = %v, want nil (B's live claim must not block A)", err)
	}
	pollUntil(t, core.RunSucceeded, func() core.RunState { return getRun(t, store, runA.ID).State })
	requireExecCalls(t, exec, 1, "A must run despite B's live claim")
	requireRunState(t, store, runB.ID, core.RunNeedsReconcile, "unchanged by A's recovery")
}

// An attempt force-admitted earlier has an undelivered decision; a fresh process must never re-admit it.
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
	requireExecCalls(t, exec1, 1, "after admission")
	requireRunState(t, store, run.ID, core.RunWaitingApproval, "after admission")
	// Reserve a decision exactly as Send would, but never deliver it.
	if _, err := engine.ReserveDecisionForTest(context.Background(), first, string(attempt.ID), "alice", true); err != nil {
		t.Fatalf("ReserveDecisionForTest: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("Close (first): %v", err)
	}

	exec2 := &countedExecutor{}
	second := mustOpenEngineT(t, root, store, exec2, "second")
	if err := second.RecoverAttempt(context.Background(), run.ID, string(attempt.ID)); err != nil {
		t.Fatalf("RecoverAttempt: %v", err)
	}
	requireExecCalls(t, exec2, 0, "no re-execution of an unresolved managed attempt")
	if n, cerr := engine.CountApprovalNotificationsForTest(context.Background(), second, string(attempt.ID)); cerr != nil || n != 0 {
		t.Fatalf("approval notifications = %d err=%v, want 0 (never delivered to an unresolved managed attempt)", n, cerr)
	}
	if _, _, decided, derr := engine.DecidedDecisionForTest(context.Background(), second, string(attempt.ID)); derr != nil || !decided {
		t.Fatalf("decision decided=%v err=%v, want the original reservation still present", decided, derr)
	}
	requireRunState(t, store, run.ID, core.RunNeedsReconcile, "")
}

// N concurrent claims for one attempt must report exactly one freshlyClaimed=true; -race catches races.
func TestClaimPendingManagedFor_ConcurrentCallsForSameAttempt_ExactlyOneFresh(t *testing.T) {
	root, store := openRootedStore(t)
	eng := mustOpenEngineT(t, root, store, &countedExecutor{}, "")

	run, attempt := newAttempt(t, store, "recover-attempt-concurrent-claim")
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

// RecoverAttempt(A) must not claim unrelated managed B; a later Recover must still claim and dispatch it.
func TestRecoverAttempt_ThenRecover_StillClaimsEligibleManagedAttempt(t *testing.T) {
	root, store := openRootedStore(t)
	exec := &countedExecutor{}
	runA, attemptA := mustStartGatedThenClose(t, root, store, exec, "recover-attempt-sweep-a")
	runB, attemptB := newAttempt(t, store, "recover-attempt-sweep-b")

	second := mustOpenEngineT(t, root, store, exec, "second")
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

// After RecoverAttempt(A), WaitForEvent(B) must still run the sweep and recover B's dead executor.
func TestRecoverAttempt_ThenWaitForEvent_StillRecoversPendingAttempt(t *testing.T) {
	root, store := openRootedStore(t)
	exec := &countedExecutor{}
	runA, attemptA, runB, attemptB := mustStartTwoGatedThenClose(t, root, store, exec, false, "recover-attempt-sweep-wait-a", "recover-attempt-sweep-wait-b")

	second := mustOpenEngineT(t, root, store, exec, "second")
	if err := second.RecoverAttempt(context.Background(), runA.ID, string(attemptA.ID)); err != nil {
		t.Fatalf("RecoverAttempt(A): %v", err)
	}
	if err := second.WaitForEvent(context.Background(), runB.ID, string(attemptB.ID)); err != nil {
		t.Fatalf("WaitForEvent(B) = %v, want nil (the generic sweep must still recover B's dead executor)", err)
	}
	// The real proof: a decision now actually resolves the run.
	if err := second.Send(context.Background(), runB.ID, "approval", string(attemptB.ID), "alice", true); err != nil {
		t.Fatalf("Send(B): %v", err)
	}
	pollUntil(t, core.RunSucceeded, func() core.RunState { return getRun(t, store, runB.ID).State })
}

// A second RecoverAttempt(A) must block while the per-attempt lock is held; B cancelling frees A later.
func TestRecoverAttempt_ConcurrentCallsForSameAttempt_SerializeClaimAndRelease(t *testing.T) {
	root, store := openRootedStore(t)
	exec := &countedExecutor{}
	runA, attemptA, runB, attemptB := mustStartTwoGatedThenClose(t, root, store, exec, true, "recover-attempt-concurrent-a", "recover-attempt-concurrent-b")

	second := mustOpenEngineT(t, root, store, exec, "second")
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

	third := mustOpenEngineT(t, root, store, exec, "third")
	if fresh, cerr := engine.ClaimPendingManagedForTest(context.Background(), third, string(attemptA.ID)); cerr == nil && fresh {
		t.Fatal("a competing engine claimed A while the successful engine still holds it")
	}
}

// WaitForEvent must register its waiter before its own sweep can signal an approval; pausing proves this.
func TestRecoverAttempt_WaitForEventRegistersBeforeGenericSweepCanSignal(t *testing.T) {
	root, store := openRootedStore(t)
	run, attempt := startManagedMidFlight(t, root, store, "waitforevent-register-before-sweep")
	second := mustOpenEngineT(t, root, store, &countedExecutor{}, "")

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
