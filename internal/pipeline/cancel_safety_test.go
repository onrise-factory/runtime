package pipeline

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/csfs"
)

// TestReconcileManagedEngine_CallerCtxCancelDuringActiveStepAwaitsSafelyBeforeClose
// proves Factory #100 pass 3's blocker 3: reconcileManagedEngine's own
// WaitForEvent-error handling used to treat ONLY engine.ErrWaitForEventTimeout
// as "not yet settled, safely await before Close" -- a genuine caller ctx
// cancellation (never an engine.Cancel call; here, an outer deadline or
// signal handler unrelated to the attempt itself) fell through the same
// "if !errors.Is(err, ErrWaitForEventTimeout) { return err }" check and
// returned immediately, running the deferred Close while the attempt's
// own run_agent step was still genuinely, actively executing in the
// background goroutine Recover's own Launch started. Close shuts down
// the underlying DBOS context mid-step; since an interrupted step's
// result is never checkpointed, the NEXT recovery's own Launch would
// then replay (duplicate) it instead of resuming past it. This drives a
// real pipeline cancellation during exactly that delayed, still-
// executing pre-step window and proves two things together: Recover
// must not return (and so must not Close) until the step actually
// finishes, and once it does, Recover still propagates the real
// cancellation rather than masking it as success.
func TestReconcileManagedEngine_CallerCtxCancelDuringActiveStepAwaitsSafelyBeforeClose(t *testing.T) {
	const attemptID = "attempt1"
	p, home, agent := blockingAttemptFixture(t, attemptID)
	load := LoadResult{Factory: csfs.Factory{Name: "demo", Pipeline: csfs.Pipeline{Stages: []csfs.Stage{{Name: "write", Prompt: "write"}}}}}
	eng := openBlockingAttemptEngine(t, p, home, attemptID, load)
	go func() {
		_ = eng.Start(context.Background(), "run1", core.Attempt{ID: attemptID, StartedAt: time.Now().UTC()}, "")
	}()

	select {
	case <-agent.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("attempt never entered its run_agent step")
	}
	beginRunningOwnership(t, home, attemptID, deadProcess(t), deadProcess(t))
	if err := eng.Close(); err != nil {
		t.Fatal(err)
	}

	recoverCtx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- p.Recover(recoverCtx, load, "run1") }()

	// Recovery resumes the attempt through its own real engine, re-admits
	// it (dead-process ownership), and genuinely re-enters the step --
	// the same realistic mid-flight shape
	// TestRecover_RunRunningGovernedAttemptResumesViaEngineNotWorktreeReset
	// already proves, now with the caller's own ctx cancelled while it is
	// still actively running.
	select {
	case <-agent.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("recovery never resumed the attempt's own run_agent step via the engine")
	}
	cancel()

	// Must NOT return yet: the step is still genuinely executing, and
	// returning now (running the deferred Close while it is) is exactly
	// the premature-Close/duplicate-replay bug this test exists to catch.
	select {
	case err := <-done:
		t.Fatalf("Pipeline.Recover returned early (err=%v) before its own actively-executing step finished", err)
	case <-time.After(300 * time.Millisecond):
	}

	close(agent.release) // only now does the step actually finish

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Pipeline.Recover error = %v, want context.Canceled (propagated once safely past the active step)", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Pipeline.Recover never returned after its own step actually finished")
	}

	// No duplicate replay: a second, independent recovery call must never
	// re-invoke the agent for this same, already-checkpointed step.
	callsAfterFirstRecover := agent.calls.Load()
	if err := p.Recover(context.Background(), load, "run1"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for getRecoveryRun(t, p).State != core.RunFailed {
		if time.Now().After(deadline) {
			t.Fatalf("run state = %q, want %q", getRecoveryRun(t, p).State, core.RunFailed)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if n := agent.calls.Load(); n != callsAfterFirstRecover {
		t.Fatalf("agent calls after a second, independent Recover = %d, want unchanged %d (no duplicate replay)", n, callsAfterFirstRecover)
	}
}

// TestReconcileManagedEngine_CallerCtxCancelWhileParkedForAdmissionReturnsPromptly
// proves blocker 3's companion "no hangs" half, for the delayed pre-step
// case where nothing is actively executing at all: an attempt genuinely
// parked in awaitAdmission's own poll loop, its own recorded progress too
// untrustworthy to ever admit (an invalid StepID, reachedRunAgentStepIDs'
// own ok=false -- a fast, structural denial, deliberately not a live-
// process liveness check, which has its own unrelated, much longer grace
// period: this test is about this fix's own context handling, not that).
// Measured directly (not through this test's own black-box timing),
// WaitForEvent and the fresh-context AwaitStepExecutionDone call both
// return in well under a second for exactly this shape -- the one
// remaining cost in reconcileManagedEngine's own total wall-clock time
// is its deferred Close's own tdbos.Shutdown(dctx, 10s) grace period for
// the still-parked replay goroutine it leaves behind, a pre-existing
// cost this fix neither introduces nor controls. The bound below is set
// well above that known ~10s floor but strictly below this fix's own
// 30s recoveryStepAwaitBound ceiling, so a regression that made
// AwaitStepExecutionDone itself block for its full bound (rather than
// returning immediately on parkedForAdmission) would still be caught.
func TestReconcileManagedEngine_CallerCtxCancelWhileParkedForAdmissionReturnsPromptly(t *testing.T) {
	const attemptID = "attempt1"
	p, home, _ := recoveryFixture(t, core.RunRunning, attemptID)
	first := parkManagedAttemptForTest(t, home, p.options.Store, "run1", attemptID, 1)
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	// An invalid StepID (negative stage) fails reachedRunAgentStepIDs'
	// own sanity check -- crossRunRecoveryAdmissionCheck's "!ok { return
	// nil }" branch denies fast, never reaching the slower,
	// live-process-grace-period ownership path at all.
	if err := writeStep(home, "run1", attemptID, interruptedStep{Stage: "x", Kind: core.StepCommit, StepID: "-1/commit", Status: stepNeedsReconcile}); err != nil {
		t.Fatal(err)
	}

	recoverCtx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)

	start := time.Now()
	err := p.reconcileManagedEngine(recoverCtx, recoveryLoad(), "run1")
	elapsed := time.Since(start)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("reconcileManagedEngine error = %v, want context.Canceled", err)
	}
	if elapsed > 20*time.Second {
		t.Fatalf("reconcileManagedEngine took %v after its own ctx was cancelled while merely parked for admission, want well under its own 30s safety ceiling", elapsed)
	}
	if got := getRunState(t, p.options.Store, "run1"); got != core.RunNeedsReconcile {
		t.Fatalf("run state = %q, want unchanged %q (never admitted on untrustworthy progress)", got, core.RunNeedsReconcile)
	}
}

// TestReconcileManagedEngine_AwaitCeilingExpiry_DefersCloseUntilStepFinishes
// proves pass 4 review's finding 2: recoveryStepAwaitBound exists so
// reconcileManagedEngine never hangs forever behind an actively
// executing step, but the bound expiring is not itself proof the step
// has stopped -- a real step may legitimately still be running past it.
// The old code returned AwaitStepExecutionDone's own expiry error
// straight into the deferred Close above regardless, interrupting that
// still-live step: an interrupted step's result is never checkpointed,
// so the next recovery replays (duplicates) it instead of resuming past
// it, the exact bug blocker 3 closed, just past a longer horizon.
// recoveryStepAwaitBound is shrunk to make the ceiling genuinely expire
// here, fast and deterministically, while agent.release is still held
// closed -- not to simulate a slow step by waiting out the real 30s.
func TestReconcileManagedEngine_AwaitCeilingExpiry_DefersCloseUntilStepFinishes(t *testing.T) {
	orig := recoveryStepAwaitBound
	recoveryStepAwaitBound = 50 * time.Millisecond
	t.Cleanup(func() { recoveryStepAwaitBound = orig })

	const attemptID = "attempt1"
	p, home, agent := blockingAttemptFixture(t, attemptID)
	load := LoadResult{Factory: csfs.Factory{Name: "demo", Pipeline: csfs.Pipeline{Stages: []csfs.Stage{{Name: "write", Prompt: "write"}}}}}
	eng := openBlockingAttemptEngine(t, p, home, attemptID, load)
	go func() {
		_ = eng.Start(context.Background(), "run1", core.Attempt{ID: attemptID, StartedAt: time.Now().UTC()}, "")
	}()

	select {
	case <-agent.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("attempt never entered its run_agent step")
	}
	beginRunningOwnership(t, home, attemptID, deadProcess(t), deadProcess(t))
	if err := eng.Close(); err != nil {
		t.Fatal(err)
	}

	closed := make(chan struct{})
	p.onDeferredRecoveryCloseForTest = func() { close(closed) }

	// No caller deadline: WaitForEvent's own internal ~2s bound is what
	// reaches "not yet settled" here (ErrWaitForEventTimeout), exactly
	// as it would for any caller, cancelled or not; recoveryStepAwaitBound
	// alone (shrunk above) is what then expires fast and deterministically
	// while the step is still genuinely blocked on agent.release.
	done := make(chan error, 1)
	go func() { done <- p.Recover(context.Background(), load, "run1") }()

	select {
	case <-agent.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("recovery never resumed the attempt's own run_agent step via the engine")
	}

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Pipeline.Recover error = %v, want nil (a still-executing step is legitimately parked, not a failure)", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Pipeline.Recover never returned after its own await ceiling elapsed")
	}

	// Must not have closed yet: the step is still genuinely executing,
	// and closing now (running the deferred Close while it is) is
	// exactly the premature-Close/duplicate-replay bug this test exists
	// to catch.
	select {
	case <-closed:
		t.Fatal("Engine closed while its own step was still genuinely executing")
	default:
	}
	if n := agent.calls.Load(); n != 2 {
		t.Fatalf("agent calls while the resumed step was still running = %d, want 2 (the original blocked call, plus this recovery's own replay)", n)
	}

	close(agent.release) // only now does the step actually finish

	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("detached Close never ran after the step actually finished")
	}

	deadline := time.Now().Add(5 * time.Second)
	for getRecoveryRun(t, p).State != core.RunFailed {
		if time.Now().After(deadline) {
			t.Fatalf("run state = %q, want %q", getRecoveryRun(t, p).State, core.RunFailed)
		}
		time.Sleep(5 * time.Millisecond)
	}

	// A second, independent recovery call must never re-invoke the agent
	// for this same, already-checkpointed step (exactly once).
	callsAfterFirstRecover := agent.calls.Load()
	if err := p.Recover(context.Background(), load, "run1"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if n := agent.calls.Load(); n != callsAfterFirstRecover {
		t.Fatalf("agent calls after a second, independent Recover = %d, want unchanged %d (no duplicate replay)", n, callsAfterFirstRecover)
	}
}
