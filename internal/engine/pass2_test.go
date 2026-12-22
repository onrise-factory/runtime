package engine_test

import (
	"context"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/engine"
)

// TestStart_TriggersAdmissionSweepForOtherPendingAttempts proves Factory
// #100 pass 2's blocker 1: the admission sweep that verifies every
// still-unadmitted managed attempt must run before this Engine's own
// one-time Launch, no matter which caller -- Start, WaitForEvent or
// Recover -- actually triggers it (ensureLaunched's launchOnce fires for
// whichever gets there first). Before this fix, that sweep lived only in
// Recover's own body: a caller that reached Launch through Start (the
// same path pipeline.go's own Open-then-Start takes, never calling
// Recover at all) replayed every other pending managed attempt sharing
// this home's onrise.db without ever giving recoveryAdmissionCheck a
// chance to run for it first.
func TestStart_TriggersAdmissionSweepForOtherPendingAttempts(t *testing.T) {
	root, store := openRootedStore(t)

	// otherRun's attempt is managed and durably PENDING in DBOS (Start
	// got as far as RunWorkflow, then this process crashed before it was
	// ever admitted) -- modeling exactly the mid-flight shape Launch's
	// own replay would otherwise resume ungated.
	otherRun := createRun(t, store, "sweep-via-start-other")
	otherAttempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	first, err := engine.Open(context.Background(), root, store, &countedExecutor{})
	if err != nil {
		t.Fatalf("engine.Open (first): %v", err)
	}
	if err := first.Start(context.Background(), otherRun.ID, otherAttempt, ""); err != nil {
		t.Fatalf("Start (other): %v", err)
	}
	if err := engine.MarkManagedForTest(context.Background(), first, string(otherAttempt.ID), 42); err != nil {
		t.Fatalf("MarkManagedForTest: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("Close (first): %v", err)
	}

	// A fresh Engine, configured with WithRecoveryAdmissionCheck, never
	// calls Recover at all -- only Start, for an unrelated new run, the
	// same shape pipeline.go's own Pipeline.Run takes.
	checked := make(chan string, 4)
	second, err := engine.Open(context.Background(), root, store, &countedExecutor{}, engine.WithRecoveryAdmissionCheck(
		func(_ context.Context, attemptID string) error {
			checked <- attemptID
			return nil // declines: proof is never actually supplied in this test
		},
	))
	if err != nil {
		t.Fatalf("engine.Open (second): %v", err)
	}
	t.Cleanup(func() { _ = second.Close() })

	newRun := createRun(t, store, "sweep-via-start-new")
	newAttempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	if err := second.Start(context.Background(), newRun.ID, newAttempt, ""); err != nil {
		t.Fatalf("Start (new): %v", err)
	}

	select {
	case got := <-checked:
		if got != string(otherAttempt.ID) {
			t.Fatalf("recoveryAdmissionCheck called for %q, want %q", got, otherAttempt.ID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Start never triggered the pre-Launch admission sweep for the other pending managed attempt")
	}
}

// TestWaitForEvent_TriggersAdmissionSweepForOtherPendingAttempts is the
// same proof for WaitForEvent as the other caller that can trigger this
// Engine's one-time Launch.
func TestWaitForEvent_TriggersAdmissionSweepForOtherPendingAttempts(t *testing.T) {
	root, store := openRootedStore(t)

	otherRun := createRun(t, store, "sweep-via-wait-other")
	otherAttempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	first, err := engine.Open(context.Background(), root, store, &countedExecutor{})
	if err != nil {
		t.Fatalf("engine.Open (first): %v", err)
	}
	if err := first.Start(context.Background(), otherRun.ID, otherAttempt, ""); err != nil {
		t.Fatalf("Start (other): %v", err)
	}
	if err := engine.MarkManagedForTest(context.Background(), first, string(otherAttempt.ID), 7); err != nil {
		t.Fatalf("MarkManagedForTest: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("Close (first): %v", err)
	}

	checked := make(chan string, 4)
	second, err := engine.Open(context.Background(), root, store, &countedExecutor{}, engine.WithRecoveryAdmissionCheck(
		func(_ context.Context, attemptID string) error {
			checked <- attemptID
			return nil
		},
	))
	if err != nil {
		t.Fatalf("engine.Open (second): %v", err)
	}
	t.Cleanup(func() { _ = second.Close() })

	if err := second.WaitForEvent(context.Background(), otherRun.ID, "attempt-never-dispatched-on-second"); err != nil {
		t.Fatalf("WaitForEvent: %v", err)
	}

	select {
	case got := <-checked:
		if got != string(otherAttempt.ID) {
			t.Fatalf("recoveryAdmissionCheck called for %q, want %q", got, otherAttempt.ID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("WaitForEvent never triggered the pre-Launch admission sweep for the other pending managed attempt")
	}
}

// TestRecover_UndeliveredDecisionOnUnadmittedManagedAttempt_NeverRedeliversWithoutProof
// proves Factory #100 pass 2's second half of blocker 1: Recover's own
// redelivery of a decision Send already reserved but never confirmed
// delivered (fix round 4 pass 2, issue 3) used to run unconditionally,
// with no admission check at all -- bypassing Send's own identical
// guard (row.Managed && !isAttemptAdmittedNow) for the very same
// decision. A managed attempt this process cannot (re-)verify after a
// restart must stay parked: no redelivery, no signal, until independent
// proof actually admits it.
func TestRecover_UndeliveredDecisionOnUnadmittedManagedAttempt_NeverRedeliversWithoutProof(t *testing.T) {
	root, store := openRootedStore(t)
	run := createRun(t, store, "recover-undelivered-unadmitted")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}

	first, err := engine.Open(context.Background(), root, store, &countedExecutor{})
	if err != nil {
		t.Fatalf("engine.Open (first): %v", err)
	}
	if err := first.Start(context.Background(), run.ID, attempt, "g1"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := engine.MarkManagedForTest(context.Background(), first, string(attempt.ID), 7); err != nil {
		t.Fatalf("MarkManagedForTest: %v", err)
	}
	// Models a prior process's Send that reserved the decision (its own
	// admission guard was satisfied at the time, in that now-gone
	// process's own in-memory admitted map) and then crashed strictly
	// between reserveDecision's commit and dbos.Send's own delivery:
	// Decided stays true, Delivered stays false.
	if ok, rerr := engine.ReserveDecisionForTest(context.Background(), first, string(attempt.ID), "alice", true); rerr != nil || !ok {
		t.Fatalf("ReserveDecisionForTest: ok=%v err=%v", ok, rerr)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("Close (first): %v", err)
	}

	// Fresh process: admitted is empty again, and nothing re-admits this
	// attempt (no WithRecoveryAdmissionCheck configured) -- the
	// decided-but-undelivered decision must stay exactly where it is.
	second := reopenAndRecover(t, root, store, &countedExecutor{})
	t.Cleanup(func() { _ = second.Close() })
	time.Sleep(200 * time.Millisecond)

	if n, cerr := engine.CountApprovalNotificationsForTest(context.Background(), second, string(attempt.ID)); cerr != nil {
		t.Fatalf("CountApprovalNotificationsForTest: %v", cerr)
	} else if n != 0 {
		t.Fatalf("approval notifications after unadmitted Recover = %d, want 0 (never redeliver without proof)", n)
	}
	if got := getRun(t, store, run.ID).State; got != core.RunWaitingApproval {
		t.Fatalf("run state after unadmitted Recover = %q, want unchanged %q", got, core.RunWaitingApproval)
	}

	// Once admission is actually proven, the exact same reserved
	// decision is delivered -- exactly once -- and the run finishes.
	if err := second.AdmitManagedAttempt(context.Background(), string(attempt.ID), 7); err != nil {
		t.Fatalf("AdmitManagedAttempt: %v", err)
	}
	if err := second.Recover(context.Background()); err != nil {
		t.Fatalf("Recover (after admission): %v", err)
	}
	pollUntil(t, core.RunSucceeded, func() core.RunState { return getRun(t, store, run.ID).State })
	if n, cerr := engine.CountApprovalNotificationsForTest(context.Background(), second, string(attempt.ID)); cerr != nil {
		t.Fatalf("CountApprovalNotificationsForTest: %v", cerr)
	} else if n != 1 {
		t.Fatalf("approval notifications after admission = %d, want 1 (exactly once)", n)
	}
}

// TestAwaitStepExecutionDone_WaitsThroughPreExecutionDelay proves Factory
// #100 pass 2's blocker 3: AwaitStepExecutionDone must never fall
// through to nil merely because a dispatched workflow's own goroutine
// has not yet reached markStepExecuting -- the "delayed start" race.
// Before this fix, a caller (reconcileManagedEngine's own sequence)
// racing a slow-to-schedule replay goroutine could see "nothing
// executing" and proceed straight to Close, shutting down the
// underlying DBOS context right as (or just before) that goroutine
// actually started its one real step -- an interrupted step is never
// checkpointed, so the next recovery would replay (duplicate) it. This
// also proves the companion "close before durable checkpoint" half:
// once AwaitStepExecutionDone does return, the step's own result must
// already be durably checkpointed, never merely "the closure returned,"
// so a process that closes this Engine at exactly that moment and
// reopens never re-executes the step.
func TestAwaitStepExecutionDone_WaitsThroughPreExecutionDelay(t *testing.T) {
	root, store := openRootedStore(t)
	run := createRun(t, store, "await-delayed-start")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}

	first, err := engine.Open(context.Background(), root, store, &countedExecutor{})
	if err != nil {
		t.Fatalf("engine.Open (first): %v", err)
	}
	if err := engine.RecordIntentOnlyAttemptForTest(first, run.ID, attempt); err != nil {
		t.Fatalf("RecordIntentOnlyAttemptForTest: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("Close (first): %v", err)
	}

	exec := &countedExecutor{}
	second, err := engine.Open(context.Background(), root, store, exec)
	if err != nil {
		t.Fatalf("engine.Open (second): %v", err)
	}
	t.Cleanup(func() { _ = second.Close() })

	entered := make(chan struct{})
	release := make(chan struct{})
	engine.SetPreStepHookForTest(second, func(id string) {
		if id != string(attempt.ID) {
			return
		}
		close(entered)
		<-release
	})

	if err := second.Recover(context.Background()); err != nil {
		t.Fatalf("Recover: %v", err)
	}

	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("replay goroutine never reached the pre-step hook")
	}

	awaitDone := make(chan error, 1)
	go func() { awaitDone <- second.AwaitStepExecutionDone(context.Background(), string(attempt.ID)) }()

	select {
	case err := <-awaitDone:
		t.Fatalf("AwaitStepExecutionDone returned early (err=%v) while the delayed step had not finished", err)
	case <-time.After(200 * time.Millisecond):
	}

	close(release)

	select {
	case err := <-awaitDone:
		if err != nil {
			t.Fatalf("AwaitStepExecutionDone: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("AwaitStepExecutionDone never returned after the step finished")
	}
	if n := exec.calls.Load(); n != 1 {
		t.Fatalf("executor calls = %d, want 1", n)
	}

	// Close right when AwaitStepExecutionDone reported done, then reopen:
	// if the signal had fired before DBOS's own durable checkpoint write
	// actually completed, this would replay (duplicate) the step.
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
	time.Sleep(100 * time.Millisecond)
	if n := exec3.calls.Load(); n != 0 {
		t.Fatalf("executor calls after reopen = %d, want 0 (step must already have been durably checkpointed)", n)
	}
	pollUntil(t, core.RunSucceeded, func() core.RunState { return getRun(t, store, run.ID).State })
}
