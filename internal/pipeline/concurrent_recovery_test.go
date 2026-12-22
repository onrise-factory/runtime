package pipeline

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/csfs"
)

// TestReconcileManagedEngine_SecondCallBeforeDetachedCloseBlocksOnRecoveryGate
// proves pass 5 review's blocker 1: once a reconcileManagedEngine call's
// own recoveryStepAwaitBound ceiling elapses while its attempt's step is
// still genuinely executing, that call returns and hands its own eng.Close
// off to a detached goroutine -- but the Engine it opened is still very
// much active (its DBOS workflow still running the real step) until that
// goroutine's own eng.Close actually runs. A second reconcileManagedEngine
// call for the SAME run, arriving in exactly that window, must never open
// a second, competing Engine against the same still-active attempt before
// the first one actually closes: doing so risks the first engine's own
// in-flight (not yet durably checkpointed) step being raced or duplicated
// by a second engine's own Recover/Launch replay. This drives that exact
// race and proves the second call blocks on this run's own recovery gate
// until the first call's own engine genuinely closes, never executing the
// step a second time (no prelaunch or other duplicate effect) in the
// meantime.
func TestReconcileManagedEngine_SecondCallBeforeDetachedCloseBlocksOnRecoveryGate(t *testing.T) {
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

	// First call: resumes the attempt via its own real, engine-driven
	// replay, then -- recoveryStepAwaitBound shrunk above -- returns once
	// the ceiling elapses while the step is still genuinely blocked on
	// agent.release, handing its own eng.Close off to the detached
	// goroutine instead of running it synchronously.
	firstDone := make(chan error, 1)
	go func() { firstDone <- p.reconcileManagedEngine(context.Background(), load, "run1") }()

	select {
	case <-agent.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first reconcileManagedEngine never resumed the attempt's own run_agent step")
	}
	select {
	case err := <-firstDone:
		if err != nil {
			t.Fatalf("first reconcileManagedEngine error = %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("first reconcileManagedEngine never returned after its own await ceiling elapsed")
	}
	if n := agent.calls.Load(); n != 2 {
		t.Fatalf("agent calls after first reconcileManagedEngine = %d, want 2 (the original blocked call, plus this recovery's own replay)", n)
	}

	// Second call, BEFORE the first call's own engine has actually closed
	// (agent.release is still held): must block on this run's own
	// recovery gate rather than ever open a second, competing Engine for
	// the same still-active attempt (pass 5 review, blocker 1).
	secondDone := make(chan error, 1)
	go func() { secondDone <- p.reconcileManagedEngine(context.Background(), load, "run1") }()

	select {
	case err := <-secondDone:
		t.Fatalf("second reconcileManagedEngine returned early (err=%v) before the first call's own engine ever closed", err)
	case <-time.After(300 * time.Millisecond):
	}
	// No duplicate/prelaunch effect: a second, competing engine for this
	// still-active attempt must never have been opened or re-dispatched
	// the step at all while the first remains active.
	if n := agent.calls.Load(); n != 2 {
		t.Fatalf("agent calls while the second call was blocked on the gate = %d, want unchanged 2 (no duplicate/prelaunch execution across engines)", n)
	}
	select {
	case <-closed:
		t.Fatal("detached Close ran before the step actually finished")
	default:
	}

	close(agent.release) // only now does the first call's own step actually finish

	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("first call's own detached Close never ran after its step finished")
	}

	// Now that the first engine has actually closed and released this
	// run's own gate, the second call must proceed and complete.
	select {
	case err := <-secondDone:
		if err != nil {
			t.Fatalf("second reconcileManagedEngine error = %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("second reconcileManagedEngine never completed after the gate was released")
	}

	deadline := time.Now().Add(5 * time.Second)
	for getRecoveryRun(t, p).State != core.RunFailed {
		if time.Now().After(deadline) {
			t.Fatalf("run state = %q, want %q", getRecoveryRun(t, p).State, core.RunFailed)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if n := agent.calls.Load(); n != 2 {
		t.Fatalf("agent calls after the second call completed = %d, want unchanged 2 (no duplicate replay once genuinely released)", n)
	}
}

// TestPipeline_Close_JoinsDetachedRecoveryCloseGoroutine proves pass 5
// review's blocker 2: the detached goroutine reconcileManagedEngine hands
// its own eng.Close off to (recoveryStepAwaitBound's own ceiling elapsed
// while a step was still genuinely executing) used to be pure
// fire-and-forget, with no caller ever able to tell it is still
// outstanding or wait for it to finish. Pipeline.Close gives it a finite,
// explicitly joinable lifecycle: it must report the ctx deadline, never
// claim success, while the goroutine genuinely has not finished yet, and
// it must actually wait for (never force) that goroutine's own real
// completion once the step genuinely finishes.
func TestPipeline_Close_JoinsDetachedRecoveryCloseGoroutine(t *testing.T) {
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

	done := make(chan error, 1)
	go func() { done <- p.reconcileManagedEngine(context.Background(), load, "run1") }()

	select {
	case <-agent.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("recovery never resumed the attempt's own run_agent step")
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("reconcileManagedEngine error = %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reconcileManagedEngine never returned after its own await ceiling elapsed")
	}

	// The step is still genuinely executing (agent.release not yet
	// closed): Close must report the ctx deadline, never pretend the
	// detached goroutine has already finished, while nothing has
	// actually joined yet.
	shortCtx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if err := p.Close(shortCtx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Pipeline.Close while the detached goroutine is still outstanding = %v, want context.DeadlineExceeded", err)
	}

	close(agent.release) // only now does the step actually finish

	if err := p.Close(context.Background()); err != nil {
		t.Fatalf("Pipeline.Close after the step genuinely finished: %v", err)
	}
}
