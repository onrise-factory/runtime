package engine_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/engine"
	"github.com/onrise-factory/runtime/internal/store/sqlite"
)

func TestClose_IndependentProcessPeer(t *testing.T) {
	if root := os.Getenv("ONRISE_ENGINE_TEST_PEER_HOME"); root != "" {
		store, err := sqlite.Open(context.Background(), sqlite.WithRoot(root))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = store.Close() }()
		executor := &shutdownCountingExecutor{}
		eng, err := engine.Open(context.Background(), root, store, executor)
		if err != nil {
			t.Fatal(err)
		}
		if err := eng.Recover(context.Background()); err != nil {
			t.Fatal(err)
		}
		if _, err := fmt.Fprintln(os.Stdout, "PEER_READY"); err != nil {
			t.Fatal(err)
		}
		_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
		if err := eng.Close(); err != nil {
			t.Fatal(err)
		}
		if got := executor.calls.Load(); got != 0 {
			t.Fatalf("peer replay effects = %d, want 0", got)
		}
		return
	}
	root := t.TempDir()
	store, err := sqlite.Open(context.Background(), sqlite.WithRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	executor := &shutdownBlockingExecutor{started: make(chan struct{}), release: make(chan struct{}), result: core.StepResult{Status: core.StepSucceeded}}
	eng, err := engine.Open(context.Background(), root, store, executor)
	if err != nil {
		t.Fatal(err)
	}
	engine.SetShutdownTimeoutForTest(eng, 100*time.Millisecond)
	run := createRun(t, store, "run-process-owner")
	startDone := make(chan error, 1)
	go func() {
		startDone <- eng.Start(context.Background(), run.ID, core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}, "")
	}()
	select {
	case <-executor.started:
	case <-time.After(2 * time.Second):
		t.Fatal("owner step did not start")
	}
	if err := eng.Close(); !errors.Is(err, engine.ErrShutdownIncomplete) {
		t.Fatalf("Close = %v", err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestClose_IndependentProcessPeer$") //nolint:gosec // invokes this test binary only, with a fixed test selector
	cmd.Env = append(os.Environ(), "ONRISE_ENGINE_TEST_PEER_HOME="+root)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	ready := make(chan string, 1)
	go func() { line, _ := bufio.NewReader(stdout).ReadString('\n'); ready <- line }()
	select {
	case line := <-ready:
		if !strings.Contains(line, "PEER_READY") {
			t.Fatalf("peer startup: %q", line)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("peer did not launch")
	}
	if got := executor.calls.Load(); got != 1 {
		t.Fatalf("owner effects before release = %d", got)
	}
	close(executor.release)
	select {
	case err := <-startDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("owner Start did not complete")
	}
	if err := eng.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := stdin.Write([]byte("done\n")); err != nil {
		t.Fatal(err)
	}
	_ = stdin.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatalf("peer process: %v", err)
	}
}

// shutdownBlockingExecutor holds core.Executor.Run open until release is
// closed, signaling started first -- letting a test synchronize precisely
// with "the step is now executing inside the DBOS workflow goroutine".
type shutdownBlockingExecutor struct {
	started chan struct{}
	release chan struct{}
	result  core.StepResult
	calls   atomic.Int32
}

type shutdownCountingExecutor struct{ calls atomic.Int32 }

func (e *shutdownCountingExecutor) Run(_ context.Context, _ core.StepInput) (core.StepResult, error) {
	e.calls.Add(1)
	return core.StepResult{Status: core.StepSucceeded}, nil
}

func (b *shutdownBlockingExecutor) Run(_ context.Context, _ core.StepInput) (core.StepResult, error) {
	b.calls.Add(1)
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
	if err := engine.ProbeBackingForTest(eng); err != nil {
		t.Fatalf("backing DB/log after timeout: %v", err)
	}

	// A second, concurrent attempt to Close while still blocked must
	// behave identically -- never panic on a handle the first call
	// already closed, because it must not have closed anything.
	closeResults := make(chan error, 2)
	go func() { closeResults <- eng.Close() }()
	go func() { closeResults <- eng.Close() }()
	for range 2 {
		if err := <-closeResults; !errors.Is(err, engine.ErrShutdownIncomplete) {
			t.Fatalf("concurrent Close while step active = %v, want ErrShutdownIncomplete", err)
		}
	}
	if engine.ClosedForTest(eng) {
		t.Fatal("second Close marked the engine closed despite ErrShutdownIncomplete")
	}
	peerExec := &shutdownCountingExecutor{}
	peer, err := engine.Open(context.Background(), root, store, peerExec)
	if err != nil {
		t.Fatalf("second engine Open: %v", err)
	}
	peerDone := make(chan error, 1)
	go func() { peerDone <- peer.Recover(context.Background()) }()
	select {
	case err := <-peerDone:
		if err != nil {
			t.Fatalf("second engine Recover: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("second engine Launch blocked on active workflow")
	}
	if got := exec.calls.Load(); got != 1 {
		t.Fatalf("first executor calls = %d, want 1", got)
	}
	if got := peerExec.calls.Load(); got != 0 {
		t.Fatalf("peer executor before release = %d, want 0", got)
	}
	unrelated := createRun(t, store, "run-peer-unrelated")
	if err := peer.Start(context.Background(), unrelated.ID, core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}, ""); err != nil {
		t.Fatalf("unrelated peer Start while first blocked: %v", err)
	}
	if got := peerExec.calls.Load(); got != 1 {
		t.Fatalf("peer unrelated executor calls = %d, want 1", got)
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
		if startErr != nil {
			t.Fatalf("Start after release: %v", startErr)
		}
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
	if err := peer.Close(); err != nil {
		t.Fatalf("second engine Close: %v", err)
	}
	if got := exec.calls.Load(); got != 1 {
		t.Fatalf("executor calls = %d, want 1", got)
	}
	if got := peerExec.calls.Load(); got != 1 {
		t.Fatalf("peer executor calls = %d, want only unrelated run", got)
	}
	reopenedExec := &shutdownCountingExecutor{}
	reopened, err := engine.Open(context.Background(), root, store, reopenedExec)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if err := reopened.Recover(context.Background()); err != nil {
		t.Fatalf("recover after reopen: %v", err)
	}
	if err := reopened.Close(); err != nil {
		t.Fatalf("close reopened engine: %v", err)
	}
	if got := reopenedExec.calls.Load(); got != 0 {
		t.Fatalf("reopened executor calls = %d, want 0", got)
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
