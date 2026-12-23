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
		t.Fatalf("engine.Open(%s): %v", label, err)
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
	requireNoErr(t, engine.BindManagedAttemptForTest(context.Background(), eng, runID, attempt, generation), "BindManagedAttemptForTest")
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
	requireNoErr(t, engine.RecordIntentOnlyAttemptForTest(eng, run.ID, attempt), "record intent-only attempt")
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

// requireErrIs fails unless err wraps want.
func requireErrIs(t *testing.T, err, want error, msg string) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("%s = %v, want %v", msg, err, want)
	}
}

// requireNoErr fails with msg if err is non-nil.
func requireNoErr(t *testing.T, err error, msg string) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", msg, err)
	}
}

// A and B both crashed before RunWorkflow; recovering A alone must never dispatch B too.
func TestRecoverAttempt_IntentWithoutWorkflow_ResumesOnlyNamedAttempt(t *testing.T) {
	root, store := openRootedStore(t)
	exec := &countedExecutor{}

	setup := mustOpenEngine(t, root, store, exec, "setup")
	runA, attemptA := recordUnfinishedAttempt(t, store, setup, "recover-attempt-a")
	runB, _ := recordUnfinishedAttempt(t, store, setup, "recover-attempt-b")
	requireNoErr(t, setup.Close(), "Close (setup)")

	resumed := mustOpenEngineT(t, root, store, exec, "resumed")
	requireNoErr(t, resumed.RecoverAttempt(context.Background(), runA.ID, string(attemptA.ID)), "RecoverAttempt")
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
	requireErrIs(t, eng.RecoverAttempt(context.Background(), "some-other-run", string(attempt.ID)), engine.ErrAttemptRunMismatch, "RecoverAttempt")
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
	requireErrIs(t, eng.RecoverAttempt(context.Background(), run.ID, string(core.NewAttemptID())), engine.ErrAttemptUnknown, "RecoverAttempt")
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

	requireNoErr(t, eng.RecoverAttempt(context.Background(), run.ID, string(attempt.ID)), "RecoverAttempt")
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
	requireNoErr(t, ownership.Launch(context.Background(), dir, record, func() (int, error) { return 424243, nil }), "ownership.Launch")

	requireNoErr(t, eng.RecoverAttempt(context.Background(), run.ID, string(attempt.ID)), "RecoverAttempt")
	requireExecCalls(t, exec, 0, "live/uncertain ownership must never be replayed")
	requireRunState(t, store, run.ID, core.RunNeedsReconcile, "")
}

// startGatedWithReservedDecision starts a gated attempt and reserves, but never delivers, a decision.
func startGatedWithReservedDecision(t *testing.T, store core.Store, eng *engine.Engine, runID string, attempt core.Attempt) {
	t.Helper()
	startErr := make(chan error, 1)
	go func() { startErr <- eng.Start(context.Background(), runID, attempt, "approval") }()
	pollUntil(t, core.RunWaitingApproval, func() core.RunState { return getRun(t, store, runID).State })
	_, err := engine.ReserveDecisionForTest(context.Background(), eng, string(attempt.ID), "alice", true)
	requireNoErr(t, err, "ReserveDecisionForTest")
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

	requireNoErr(t, eng.RecoverAttempt(context.Background(), runA.ID, string(attemptA.ID)), "RecoverAttempt")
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
	requireNoErr(t, eng.Close(), "Close")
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
	requireNoErr(t, engA.Close(), "Close A")
	if !sameEngine {
		requireNoErr(t, engB.Close(), "Close B")
	}
	return runA, attemptA, runB, attemptB
}

// recoverThenApprove recovers attemptID then delivers its approval decision.
func recoverThenApprove(t *testing.T, eng *engine.Engine, runID, attemptID string) {
	t.Helper()
	requireNoErr(t, eng.RecoverAttempt(context.Background(), runID, attemptID), "RecoverAttempt")
	requireNoErr(t, eng.Send(context.Background(), runID, "approval", attemptID, "alice", true), "Send")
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

// cancelBThenRetryRecoverA cancels B then retries RecoverAttempt(A),
// proving the retry both succeeds and genuinely recovers A's executor.
func cancelBThenRetryRecoverA(t *testing.T, root string, store core.Store, eng *engine.Engine, runA core.Run, attemptA core.Attempt, runB core.Run, attemptB core.Attempt) {
	t.Helper()
	waitingB := getRun(t, store, runB.ID)
	requireNoErr(t, eng.Cancel(context.Background(), runB.ID, attemptB, waitingB.Version), "Cancel(B)")
	requireRunState(t, store, runB.ID, core.RunCancelled, "after Cancel")
	requireNoErr(t, eng.RecoverAttempt(context.Background(), runA.ID, string(attemptA.ID)), "RecoverAttempt(A) after B cancels")
	if status := workflowStatus(t, root, string(attemptA.ID)); status == "PENDING" {
		t.Fatal("workflow A still PENDING after a successful retry: executor was never actually recovered")
	}
}

// A's executor dies exclusively; RecoverAttempt alone, no Recover, claims and recovers it to success.
func TestRecoverAttempt_ExclusiveInactiveExecutor_RecoversAndMakesProgress(t *testing.T) {
	root, store := openRootedStore(t)
	exec := &countedExecutor{}
	run, attempt := mustStartGatedThenClose(t, root, store, exec, "recover-attempt-exclusive-executor")

	second := mustOpenEngineT(t, root, store, exec, "second")
	recoverThenApprove(t, second, run.ID, string(attempt.ID))
	pollUntil(t, core.RunSucceeded, func() core.RunState { return getRun(t, store, run.ID).State })
}

// A and B share one dead, inseparable executor: RecoverAttempt(A) must fail closed, never replaying B too.
func TestRecoverAttempt_SharedInactiveExecutor_FailsClosedWithoutMutatingB(t *testing.T) {
	root, store := openRootedStore(t)
	exec := &countedExecutor{}
	runA, attemptA, runB, attemptB := mustStartTwoGatedThenClose(t, root, store, exec, true, "recover-attempt-shared-executor-a", "recover-attempt-shared-executor-b")

	second := mustOpenEngineT(t, root, store, exec, "second")
	requireErrIs(t, second.RecoverAttempt(context.Background(), runA.ID, string(attemptA.ID)), engine.ErrAttemptRecoverySharedExecutor, "RecoverAttempt")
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
	recoverThenApprove(t, second, runA.ID, string(attemptA.ID))
	recoverThenApprove(t, second, runB.ID, string(attemptB.ID))
	pollUntil(t, core.RunSucceeded, func() core.RunState { return getRun(t, store, runA.ID).State })
	pollUntil(t, core.RunSucceeded, func() core.RunState { return getRun(t, store, runB.ID).State })
}

// A shared-executor failure must not be cached forever; cancelling B frees the executor for a retry.
func TestRecoverAttempt_SharedExecutorFailure_RetriesCleanlyAfterBCancels(t *testing.T) {
	root, store := openRootedStore(t)
	exec := &countedExecutor{}
	runA, attemptA, runB, attemptB := mustStartTwoGatedThenClose(t, root, store, exec, true, "recover-attempt-retry-a", "recover-attempt-retry-b")

	second := mustOpenEngineT(t, root, store, exec, "second")
	requireErrIs(t, second.RecoverAttempt(context.Background(), runA.ID, string(attemptA.ID)), engine.ErrAttemptRecoverySharedExecutor, "RecoverAttempt(A) first call")
	if status := workflowStatus(t, root, string(attemptA.ID)); status != "PENDING" {
		t.Fatalf("workflow A status after failed call = %q, want untouched PENDING", status)
	}

	cancelBThenRetryRecoverA(t, root, store, second, runA, attemptA, runB, attemptB)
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
	requireNoErr(t, engineLive.Recover(context.Background()), "Recover (live, claims B)")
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
	_, err := engine.ReserveDecisionForTest(context.Background(), first, string(attempt.ID), "alice", true)
	requireNoErr(t, err, "ReserveDecisionForTest")
	requireNoErr(t, first.Close(), "Close (first)")

	exec2 := &countedExecutor{}
	second := mustOpenEngineT(t, root, store, exec2, "second")
	requireNoErr(t, second.RecoverAttempt(context.Background(), run.ID, string(attempt.ID)), "RecoverAttempt")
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
	requireNoErr(t, engine.BindManagedAttemptForTest(context.Background(), eng, run.ID, attempt, 7), "BindManagedAttemptForTest")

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

	requireNoErr(t, second.RecoverAttempt(context.Background(), runA.ID, string(attemptA.ID)), "RecoverAttempt(A)")
	if engine.HasManagedClaimForTest(second, string(attemptB.ID)) {
		t.Fatal("RecoverAttempt(A) must not itself claim an unrelated managed attempt")
	}
	requireNoErr(t, second.Recover(context.Background()), "Recover")
	pollUntil(t, core.RunSucceeded, func() core.RunState { return getRun(t, store, runB.ID).State })
}

// After RecoverAttempt(A), WaitForEvent(B) must still run the sweep and recover B's dead executor.
func TestRecoverAttempt_ThenWaitForEvent_StillRecoversPendingAttempt(t *testing.T) {
	root, store := openRootedStore(t)
	exec := &countedExecutor{}
	runA, attemptA, runB, attemptB := mustStartTwoGatedThenClose(t, root, store, exec, false, "recover-attempt-sweep-wait-a", "recover-attempt-sweep-wait-b")

	second := mustOpenEngineT(t, root, store, exec, "second")
	requireNoErr(t, second.RecoverAttempt(context.Background(), runA.ID, string(attemptA.ID)), "RecoverAttempt(A)")
	if err := second.WaitForEvent(context.Background(), runB.ID, string(attemptB.ID)); err != nil {
		t.Fatalf("WaitForEvent(B) = %v, want nil (the generic sweep must still recover B's dead executor)", err)
	}
	// The real proof: a decision now actually resolves the run.
	requireNoErr(t, second.Send(context.Background(), runB.ID, "approval", string(attemptB.ID), "alice", true), "Send(B)")
	pollUntil(t, core.RunSucceeded, func() core.RunState { return getRun(t, store, runB.ID).State })
}

// A second RecoverAttempt(A) must block while the per-attempt lock is held; B cancelling frees A later.
func TestRecoverAttempt_ConcurrentCallsForSameAttempt_SerializeClaimAndRelease(t *testing.T) {
	root, store := openRootedStore(t)
	exec := &countedExecutor{}
	runA, attemptA, runB, attemptB := mustStartTwoGatedThenClose(t, root, store, exec, true, "recover-attempt-concurrent-a", "recover-attempt-concurrent-b")

	second := mustOpenEngineT(t, root, store, exec, "second")
	requireNoErr(t, engine.MarkManagedForTest(context.Background(), second, string(attemptA.ID), 13), "MarkManagedForTest")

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
	requireErrIs(t, <-firstErr, engine.ErrAttemptRecoverySharedExecutor, "first RecoverAttempt(A)")
	requireErrIs(t, <-secondDone, engine.ErrAttemptRecoverySharedExecutor, "second RecoverAttempt(A)")
	if engine.HasManagedClaimForTest(second, string(attemptA.ID)) {
		t.Fatal("A's claim left held after both concurrent callers failed closed")
	}

	cancelBThenRetryRecoverA(t, root, store, second, runA, attemptA, runB, attemptB)
	if !engine.HasManagedClaimForTest(second, string(attemptA.ID)) {
		t.Fatal("A's claim must still be held by the engine that recovered it")
	}

	third := mustOpenEngineT(t, root, store, exec, "third")
	if fresh, cerr := engine.ClaimPendingManagedForTest(context.Background(), third, string(attemptA.ID)); cerr == nil && fresh {
		t.Fatal("a competing engine claimed A while the successful engine still holds it")
	}
}

// A second WaitForEvent(B) registering during the first's sweep must
// also observe the one signal, never lost or dropped by an unregister.
func TestRecoverAttempt_WaitForEventConcurrentCallsForSameAttempt_BothObserveOneSignal(t *testing.T) {
	root, store := openRootedStore(t)
	run, attempt := startManagedMidFlight(t, root, store, "waitforevent-concurrent-subscribers")
	second := mustOpenEngineT(t, root, store, &countedExecutor{}, "")

	registered := make(chan struct{}, 2)
	engine.SetWaitRegisteredHookForTest(second, func(id string) {
		if id == string(attempt.ID) {
			registered <- struct{}{}
		}
	})
	release := make(chan struct{})
	engine.SetWaitSignalHookForTest(second, func(id string, waiting bool) {
		if id == string(attempt.ID) && waiting {
			<-release
		}
	})

	results := make([]chan error, 2)
	for i := range results {
		results[i] = make(chan error, 1)
		r := results[i]
		go func() { r <- second.WaitForEvent(context.Background(), run.ID, string(attempt.ID)) }()
		select {
		case <-registered:
		case <-time.After(5 * time.Second):
			t.Fatal("WaitForEvent(B) never registered")
		}
	}
	if n := engine.WaiterCountForTest(second, string(attempt.ID)); n != 2 {
		t.Fatalf("waiter count before release = %d, want 2 (both must be registered)", n)
	}
	close(release)

	for _, r := range results {
		select {
		case err := <-r:
			if err != nil {
				t.Fatalf("WaitForEvent = %v, want nil", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("WaitForEvent did not return after the signal")
		}
	}
	if n := engine.WaiterCountForTest(second, string(attempt.ID)); n != 0 {
		t.Fatalf("waiter count after both return = %d, want 0", n)
	}
}
