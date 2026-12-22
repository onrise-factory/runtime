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

// shutdownBlockingExecutor holds core.Executor.Run open until release is
// closed, signaling started first -- letting a test synchronize precisely
// with "the step is now executing inside the DBOS workflow goroutine".
type shutdownBlockingExecutor struct {
	started chan struct{}
	release chan struct{}
	result  core.StepResult
}

func (b *shutdownBlockingExecutor) Run(_ context.Context, _ core.StepInput) (core.StepResult, error) {
	close(b.started)
	<-b.release
	return b.result, nil
}

// TestClose_ExecutionStillActive_ReturnsErrorAndPreservesHandles is a
// regression test for Factory #100: Close used to discard tdbos.Shutdown's
// error and unconditionally close the shared *sql.DB and log file, even
// when Shutdown's own timeout expired with the workflow still actively
// executing a step. That raced the still-running execution against its
// own backing handles and would let a second engine open the same home
// and start a competing recovery pass while the first was still live.
//
// Close must instead report ErrShutdownIncomplete and leave both handles
// open so the pending step can finish safely, and a later retry -- once
// nothing is actually pending anymore -- must still succeed.
func TestClose_ExecutionStillActive_ReturnsErrorAndPreservesHandles(t *testing.T) {
	root := t.TempDir()
	store, err := sqlite.Open(context.Background(), sqlite.WithRoot(root))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}

	exec := &shutdownBlockingExecutor{
		started: make(chan struct{}),
		release: make(chan struct{}),
		result:  core.StepResult{Status: core.StepSucceeded},
	}

	eng, err := engine.Open(context.Background(), root, store, exec)
	if err != nil {
		t.Fatalf("engine.Open: %v", err)
	}
	// Short enough that the test does not wait out the real production
	// default, long enough that the step's own synchronization (started)
	// has every chance to land well before it expires.
	engine.SetShutdownTimeoutForTest(eng, 100*time.Millisecond)

	run := createRun(t, store, "run-close-active")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}

	startDone := make(chan error, 1)
	go func() { startDone <- eng.Start(context.Background(), run.ID, attempt, "") }()

	select {
	case <-exec.started:
	case <-time.After(2 * time.Second):
		t.Fatal("step never started")
	}

	// The workflow goroutine is blocked inside the step right now: Close
	// must observe DBOS's own Shutdown time out waiting for it, and must
	// not have torn down the backing handles while that is true.
	if err := eng.Close(); !errors.Is(err, engine.ErrShutdownIncomplete) {
		t.Fatalf("Close while step active = %v, want ErrShutdownIncomplete", err)
	}
	if engine.ClosedForTest(eng) {
		t.Fatal("Close marked the engine closed despite ErrShutdownIncomplete -- handles must stay open")
	}

	// A second, concurrent attempt to Close while still blocked must
	// behave identically -- never panic on a handle the first call
	// already closed, because it must not have closed anything.
	if err := eng.Close(); !errors.Is(err, engine.ErrShutdownIncomplete) {
		t.Fatalf("second Close while step active = %v, want ErrShutdownIncomplete", err)
	}
	if engine.ClosedForTest(eng) {
		t.Fatal("second Close marked the engine closed despite ErrShutdownIncomplete")
	}

	// Release the blocked step so its goroutine (and Start's) can exit --
	// Shutdown's own context cancellation (documented: "observe the
	// cancellation and unwind... not durably cancelled") may still make
	// Start itself return an error; that is DBOS's own, separate
	// unwind contract, not the handle-safety guarantee this test is
	// about, so it is drained and ignored here, only bounded so the test
	// itself never leaks the goroutine.
	close(exec.release)
	select {
	case startErr := <-startDone:
		_ = startErr
	case <-time.After(5 * time.Second):
		t.Fatal("Start never returned after release")
	}

	// Now that nothing is pending, retrying Close must actually succeed
	// and actually release the handles this time -- proving the earlier
	// timeout did not permanently wedge shutdown.
	deadline := time.Now().Add(5 * time.Second)
	for {
		err := eng.Close()
		if err == nil {
			break
		}
		if !errors.Is(err, engine.ErrShutdownIncomplete) {
			t.Fatalf("retry Close: %v", err)
		}
		if time.Now().After(deadline) {
			t.Fatal("Close never completed once the step finished")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !engine.ClosedForTest(eng) {
		t.Fatal("Close returned nil but did not mark the engine closed")
	}
}

// TestClose_NoActiveExecution_SucceedsAndIsIdempotent proves the ordinary
// path is unchanged: with nothing pending, the first Close succeeds, and
// a later, redundant Close (e.g. a deferred cleanup after an explicit
// one) stays a safe no-op rather than double-closing anything.
func TestClose_NoActiveExecution_SucceedsAndIsIdempotent(t *testing.T) {
	eng, store := newTestEngine(t, &fakeExecutor{result: core.StepResult{Status: core.StepSucceeded}})
	run := createRun(t, store, "run-close-idle")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}

	if err := eng.Start(context.Background(), run.ID, attempt, ""); err != nil {
		t.Fatalf("Start: %v", err)
	}

	if err := eng.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := eng.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}
