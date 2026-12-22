package engine_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	tdbos "github.com/dbos-inc/dbos-transact-golang/dbos"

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
}

// TestRunAttempt_ManagedBeforeFirstDispatch_NeverRunsUncheckpointedStep
// proves issue 1: a managed attempt's very first dispatch, before its
// one step has ever been checkpointed, must never let RunAsStep's
// closure -- the only code that calls the real e.exec.Run -- actually
// run it unproven. SetIntentRecordedHookForTest fires the instant
// Start's own bookkeeping lands but before RunWorkflow is ever called,
// simulating Gate 2's own, separate activation work marking this
// attempt managed in that exact gap, so runAttempt's first-ever
// execution sees Managed=true with nothing checkpointed yet -- the
// race row.Managed captured at load time cannot catch, since it
// predates any checkpoint existing at all.
func TestRunAttempt_ManagedBeforeFirstDispatch_NeverRunsUncheckpointedStep(t *testing.T) {
	exec := &countedExecutor{}
	eng, store := newTestEngine(t, exec)
	run := createRun(t, store, "managed-before-first-dispatch")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}

	engine.SetIntentRecordedHookForTest(eng, func(_, attemptID string) error {
		return engine.MarkManagedForTest(context.Background(), eng, attemptID, 33)
	})

	err := eng.Start(context.Background(), run.ID, attempt, "")
	if !errors.Is(err, engine.ErrManagedAttemptUnproven) {
		t.Fatalf("Start on a first-dispatch-managed attempt: err = %v, want ErrManagedAttemptUnproven", err)
	}
	if n := exec.calls.Load(); n != 0 {
		t.Fatalf("executor calls = %d, want 0 (uncheckpointed step must never run unproven)", n)
	}
	got := getRun(t, store, run.ID)
	if got.State != core.RunNeedsReconcile {
		t.Fatalf("run state = %q, want %q", got.State, core.RunNeedsReconcile)
	}
}

// TestRecover_ManagedAttemptMissingWorkflow_MovesToNeedsReconcile proves
// the "missing" replay case does not leave a managed attempt's run
// queued forever with no path forward: Recover moves it to
// core.RunNeedsReconcile instead of a bare skip, while still never
// handing the attempt to RunWorkflow -- and this holds across a real
// restart (a fresh Engine reopened on the same files), idempotently.
func TestRecover_ManagedAttemptMissingWorkflow_MovesToNeedsReconcile(t *testing.T) {
	root := t.TempDir()
	store, err := sqlite.Open(context.Background(), sqlite.WithRoot(root))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	run := createRun(t, store, "recover-managed-missing")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}

	exec1 := &countedExecutor{}
	first, err := engine.Open(context.Background(), root, store, exec1)
	if err != nil {
		t.Fatalf("engine.Open (first): %v", err)
	}
	if err := engine.BindManagedAttemptForTest(context.Background(), first, run.ID, attempt, 9); err != nil {
		t.Fatalf("bind: %v", err)
	}
	if err := first.Recover(context.Background()); err != nil {
		t.Fatalf("Recover (first): %v", err)
	}
	if n := exec1.calls.Load(); n != 0 {
		t.Fatalf("executor calls after first Recover = %d, want 0", n)
	}
	got := getRun(t, store, run.ID)
	if got.State != core.RunNeedsReconcile {
		t.Fatalf("run state after first Recover = %q, want %q", got.State, core.RunNeedsReconcile)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("Close (first): %v", err)
	}

	// A later restart must be idempotent: still RunNeedsReconcile, no
	// error, and the attempt still never handed to RunWorkflow.
	exec2 := &countedExecutor{}
	second, err := engine.Open(context.Background(), root, store, exec2)
	if err != nil {
		t.Fatalf("engine.Open (second): %v", err)
	}
	t.Cleanup(func() { _ = second.Close() })
	if err := second.Recover(context.Background()); err != nil {
		t.Fatalf("Recover (second): %v", err)
	}
	if n := exec2.calls.Load(); n != 0 {
		t.Fatalf("executor calls after second Recover = %d, want 0", n)
	}
	again := getRun(t, store, run.ID)
	if again.State != core.RunNeedsReconcile {
		t.Fatalf("run state after restart = %q, want unchanged %q", again.State, core.RunNeedsReconcile)
	}
}

// TestRecover_ManagedAttemptMissingWorkflowAlreadyTerminal_LeftUntouched
// proves markNeedsReconcile's own safety guard: a run that reached a
// terminal state through some other, independent call before Recover
// ever observes its managed, workflow-less attempt is left exactly as
// it was -- never routed through RunRunning first (core's own
// transition table permits no outgoing move from a terminal state at
// all), and never causing Recover to error out and abandon the rest of
// its pass.
func TestRecover_ManagedAttemptMissingWorkflowAlreadyTerminal_LeftUntouched(t *testing.T) {
	eng, store := newTestEngine(t, &countedExecutor{})
	run := createRun(t, store, "recover-managed-missing-terminal")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}

	if err := eng.Cancel(context.Background(), run.ID, attempt, 1); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	if got := getRun(t, store, run.ID).State; got != core.RunCancelled {
		t.Fatalf("run state after Cancel = %q, want %q", got, core.RunCancelled)
	}

	if err := engine.BindManagedAttemptForTest(context.Background(), eng, run.ID, attempt, 9); err != nil {
		t.Fatalf("bind: %v", err)
	}
	if err := eng.Recover(context.Background()); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if got := getRun(t, store, run.ID).State; got != core.RunCancelled {
		t.Fatalf("run state after Recover = %q, want unchanged %q", got, core.RunCancelled)
	}
}

// startManagedMidFlight starts run+attempt under the legacy path with
// gate "g1" on a fresh Engine over root, confirms it reached
// waiting_approval with exactly one step execution, marks it managed
// (simulating Factory #100 Gate 2's own, separate activation work
// landing mid-flight, before a crash), and closes that Engine -- the
// shared "restart/queued" setup every test below builds its own
// restart on top of.
func startManagedMidFlight(t *testing.T, root string, store core.Store, runName string) (core.Run, core.Attempt) {
	t.Helper()
	run := createRun(t, store, runName)
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}

	exec := &countedExecutor{}
	first, err := engine.Open(context.Background(), root, store, exec)
	if err != nil {
		t.Fatalf("engine.Open (first): %v", err)
	}
	if err := first.Start(context.Background(), run.ID, attempt, "g1"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if got := getRun(t, store, run.ID).State; got != core.RunWaitingApproval {
		t.Fatalf("run state after Start = %q, want %q", got, core.RunWaitingApproval)
	}
	if n := exec.calls.Load(); n != 1 {
		t.Fatalf("executor calls after Start = %d, want 1", n)
	}
	if err := engine.MarkManagedForTest(context.Background(), first, string(attempt.ID), 13); err != nil {
		t.Fatalf("MarkManagedForTest: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("Close (first): %v", err)
	}
	return run, attempt
}

// TestRecover_ManagedAttemptMidFlightReplay_StaysPendingWithoutRunningStep
// proves the "restart/queued" replay case fails closed by parking, not
// erroring: a later process's Recover launches DBOS, that attempt's own
// PENDING workflow replays, resumes its already-recorded approval Recv
// exactly as an ordinary (unmanaged) approval wait already does -- DBOS
// WorkflowStatusPending (recoverable: this Recv call never uses suspend
// mode, so neither the pre-existing approval wait nor this one ever
// becomes WorkflowStatusSuspended) -- never WorkflowStatusError
// (terminal, never replayed again) -- never re-runs its step, and never
// silently resumes the run, which core.Store must still report
// waiting_approval, consistent with DBOS's own non-terminal status.
// Restarting a second time (a third process) must be idempotent too.
func TestRecover_ManagedAttemptMidFlightReplay_StaysPendingWithoutRunningStep(t *testing.T) {
	root := t.TempDir()
	store, err := sqlite.Open(context.Background(), sqlite.WithRoot(root))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	run, attempt := startManagedMidFlight(t, root, store, "recover-managed-midflight")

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
	// bounded window to run and park.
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
	status, err := engine.AttemptWorkflowStatusForTest(second, string(attempt.ID))
	if err != nil {
		t.Fatalf("AttemptWorkflowStatusForTest: %v", err)
	}
	if status != tdbos.WorkflowStatusPending {
		t.Fatalf("DBOS workflow status after replay = %q, want %q (recoverable, not terminal)", status, tdbos.WorkflowStatusPending)
	}

	// A second restart (a third process) must be idempotent: no error,
	// no duplicate workflow start, status and run state unchanged.
	if err := second.Close(); err != nil {
		t.Fatalf("Close (second): %v", err)
	}
	exec3 := &countedExecutor{}
	third, err := engine.Open(context.Background(), root, store, exec3)
	if err != nil {
		t.Fatalf("engine.Open (third): %v", err)
	}
	t.Cleanup(func() { _ = third.Close() })
	if err := third.Recover(context.Background()); err != nil {
		t.Fatalf("Recover (third): %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := exec3.calls.Load(); n != 0 {
		t.Fatalf("executor calls after second restart = %d, want 0", n)
	}
	if got := getRun(t, store, run.ID); got.State != core.RunWaitingApproval {
		t.Fatalf("run state after second restart = %q, want unchanged %q", got.State, core.RunWaitingApproval)
	}
}

// TestWaitForEvent_ManagedAttemptMidFlight_TimesOutRatherThanReportingDone
// proves the waiter side of the same guarantee. Once a prior Recover's
// replay has already settled (reached its blocked Recv and dispatched
// its own one-shot waitingApproval signal, which nothing was yet
// registered to receive), a later WaitForEvent call must time out --
// its own documented behavior for a checkpoint it did not itself
// observe -- rather than ever reading DBOS's non-terminal status, or
// the absence of a fresh signal, as the attempt being done.
func TestWaitForEvent_ManagedAttemptMidFlight_TimesOutRatherThanReportingDone(t *testing.T) {
	root := t.TempDir()
	store, err := sqlite.Open(context.Background(), sqlite.WithRoot(root))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	run, attempt := startManagedMidFlight(t, root, store, "wait-managed-midflight")

	second, err := engine.Open(context.Background(), root, store, &countedExecutor{})
	if err != nil {
		t.Fatalf("engine.Open (second): %v", err)
	}
	t.Cleanup(func() { _ = second.Close() })
	if err := second.Recover(context.Background()); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	time.Sleep(300 * time.Millisecond) // let the async replay fully settle

	if err := second.WaitForEvent(context.Background(), run.ID, string(attempt.ID)); err == nil {
		t.Fatal("WaitForEvent on an already-settled parked attempt: want a timeout error, got nil (falsely reported done)")
	}
	if got := getRun(t, store, run.ID).State; got != core.RunWaitingApproval {
		t.Fatalf("run state after WaitForEvent = %q, want unchanged %q", got, core.RunWaitingApproval)
	}
}

// TestSend_ManagedAttemptMidFlight_RefusesBeforeReservingDecision proves
// issue 3: Send must refuse a managed attempt's decision before ever
// reserving it, not accept it and quietly fail to finalize the run.
// Refusing before reserveDecision ever runs leaves Decided/Delivered
// both false, preserving this exact decision for a correct, later Send
// once this attempt is no longer managed-and-unproven -- a reservation
// made now could never be undone to make room for that.
func TestSend_ManagedAttemptMidFlight_RefusesBeforeReservingDecision(t *testing.T) {
	root := t.TempDir()
	store, err := sqlite.Open(context.Background(), sqlite.WithRoot(root))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	run := createRun(t, store, "send-managed-midflight")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}

	exec := &countedExecutor{}
	eng, err := engine.Open(context.Background(), root, store, exec)
	if err != nil {
		t.Fatalf("engine.Open: %v", err)
	}
	t.Cleanup(func() { _ = eng.Close() })
	if err := eng.Start(context.Background(), run.ID, attempt, "g1"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := engine.MarkManagedForTest(context.Background(), eng, string(attempt.ID), 21); err != nil {
		t.Fatalf("MarkManagedForTest: %v", err)
	}

	err = eng.Send(context.Background(), run.ID, "g1", string(attempt.ID), "alice", true)
	if !errors.Is(err, engine.ErrManagedAttemptUnproven) {
		t.Fatalf("Send on a managed attempt: err = %v, want ErrManagedAttemptUnproven", err)
	}
	if _, _, decided, derr := engine.DecidedDecisionForTest(context.Background(), eng, string(attempt.ID)); derr != nil {
		t.Fatalf("DecidedDecisionForTest: %v", derr)
	} else if decided {
		t.Fatal("decision was reserved despite Send's managed guard refusing it")
	}
	if got := getRun(t, store, run.ID).State; got != core.RunWaitingApproval {
		t.Fatalf("run state after Send to a managed attempt = %q, want unchanged %q", got, core.RunWaitingApproval)
	}
	if n := exec.calls.Load(); n != 1 {
		t.Fatalf("executor calls after Send = %d, want 1 (step never re-run)", n)
	}
}

// TestSend_ConcurrentOnManagedAttempt_BothRefuseNothingReserved proves
// issue 3's guard handles races: two concurrent Sends for the same
// managed, mid-flight attempt each read their own fresh row (Send never
// caches one across calls) and both refuse before either ever reaches
// reserveDecision -- neither wins a reservation the other should have
// been denied too.
func TestSend_ConcurrentOnManagedAttempt_BothRefuseNothingReserved(t *testing.T) {
	root := t.TempDir()
	store, err := sqlite.Open(context.Background(), sqlite.WithRoot(root))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	run := createRun(t, store, "send-managed-concurrent")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}

	exec := &countedExecutor{}
	eng, err := engine.Open(context.Background(), root, store, exec)
	if err != nil {
		t.Fatalf("engine.Open: %v", err)
	}
	t.Cleanup(func() { _ = eng.Close() })
	if err := eng.Start(context.Background(), run.ID, attempt, "g1"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := engine.MarkManagedForTest(context.Background(), eng, string(attempt.ID), 44); err != nil {
		t.Fatalf("MarkManagedForTest: %v", err)
	}

	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = eng.Send(context.Background(), run.ID, "g1", string(attempt.ID), "alice", true)
		}(i)
	}
	wg.Wait()

	for i, serr := range errs {
		if !errors.Is(serr, engine.ErrManagedAttemptUnproven) {
			t.Fatalf("Send[%d]: err = %v, want ErrManagedAttemptUnproven", i, serr)
		}
	}
	if _, _, decided, derr := engine.DecidedDecisionForTest(context.Background(), eng, string(attempt.ID)); derr != nil {
		t.Fatalf("DecidedDecisionForTest: %v", derr)
	} else if decided {
		t.Fatal("decision was reserved despite both concurrent Sends being refused")
	}
	if n := exec.calls.Load(); n != 1 {
		t.Fatalf("executor calls = %d, want 1 (step never re-run)", n)
	}
}

// TestCancel_ManagedAttemptMidFlight_ReachesCancelledWithin1s proves
// that parking a managed attempt in Recv, instead of erroring it, never
// blocks a legitimate user cancellation: Cancel still interrupts the
// blocked Recv and moves the run to RunCancelled promptly, exactly as
// it already does for an ordinary approval wait.
func TestCancel_ManagedAttemptMidFlight_ReachesCancelledWithin1s(t *testing.T) {
	root := t.TempDir()
	store, err := sqlite.Open(context.Background(), sqlite.WithRoot(root))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	run, attempt := startManagedMidFlight(t, root, store, "cancel-managed-midflight")

	second, err := engine.Open(context.Background(), root, store, &countedExecutor{})
	if err != nil {
		t.Fatalf("engine.Open (second): %v", err)
	}
	t.Cleanup(func() { _ = second.Close() })
	if err := second.Recover(context.Background()); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	time.Sleep(200 * time.Millisecond) // let the replay actually reach the park point

	waiting := getRun(t, store, run.ID)
	start := time.Now()
	if err := second.Cancel(context.Background(), run.ID, attempt, waiting.Version); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("Cancel took %v, want <= 1s", elapsed)
	}
	if got := getRun(t, store, run.ID).State; got != core.RunCancelled {
		t.Fatalf("run state after Cancel = %q, want %q", got, core.RunCancelled)
	}
}
