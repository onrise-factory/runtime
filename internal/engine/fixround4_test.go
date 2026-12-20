package engine_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/engine"
	"github.com/onrise-factory/runtime/internal/store/sqlite"
)

// TestRecover_StoreIntentWithoutEngineRow_MarksNeedsReconcile is a
// cross-review regression test (fix round 4, issue 1): a crash between
// Start's two writes can also land the other way around from
// TestRecover_IntentWithoutWorkflow_Resumes -- core.Store durably has
// the attempt intent, but this package's own engine_attempts row (the
// only place the attempt's gate and worktree live) was never written.
// Recover has no way to safely resume such an attempt -- it would have
// to guess the gate -- so it must mark the run needs_reconcile instead
// of silently leaving it stuck, or silently guessing wrong.
func TestRecover_StoreIntentWithoutEngineRow_MarksNeedsReconcile(t *testing.T) {
	root := t.TempDir()
	store, err := sqlite.Open(context.Background(), sqlite.WithRoot(root))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	exec := &fakeExecutor{result: core.StepResult{Status: core.StepSucceeded}}

	run := createRun(t, store, "run-store-only")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}

	// Simulate a crash right after the Store commit, before this
	// package's own saveAttemptRow ever ran: record only the Store's own
	// intent, never engine.RecordIntentOnlyAttemptForTest.
	if err := store.WithTx(context.Background(), func(tx core.StoreTx) error {
		return tx.RecordAttemptIntent(context.Background(), run.ID, attempt)
	}); err != nil {
		t.Fatalf("RecordAttemptIntent: %v", err)
	}

	eng, err := engine.Open(context.Background(), root, store, exec)
	if err != nil {
		t.Fatalf("engine.Open: %v", err)
	}
	defer func() { _ = eng.Close() }()

	if err := eng.Recover(context.Background()); err != nil {
		t.Fatalf("Recover: %v", err)
	}

	got := getRun(t, store, run.ID)
	if got.State != core.RunNeedsReconcile {
		t.Fatalf("run state = %q, want %q", got.State, core.RunNeedsReconcile)
	}
}

// blockingExecutor implements core.Executor by blocking until its ctx is
// cancelled, letting a test observe whether Cancel actually propagated
// cancellation into a step that is currently executing.
type blockingExecutor struct {
	started        chan struct{}
	observedCancel chan struct{}
}

func (b *blockingExecutor) Run(ctx context.Context, _ core.StepInput) (core.StepResult, error) {
	close(b.started)
	<-ctx.Done()
	close(b.observedCancel)
	return core.StepResult{Status: core.StepCancelled}, ctx.Err()
}

// TestCancel_ExecutingStep_CancelsContextAndStopsWithin1s is a
// cross-review regression test (fix round 4, issue 2): Cancel on a run
// whose step is actively executing must cancel that step's context and
// wait for it to actually stop before recording the run cancelled,
// within AC3's 1s bound.
func TestCancel_ExecutingStep_CancelsContextAndStopsWithin1s(t *testing.T) {
	exec := &blockingExecutor{started: make(chan struct{}), observedCancel: make(chan struct{})}
	eng, store := newTestEngine(t, exec)
	run := createRun(t, store, "run-cancel-executing")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}

	startDone := make(chan error, 1)
	go func() { startDone <- eng.Start(context.Background(), run.ID, attempt, "") }()

	select {
	case <-exec.started:
	case <-time.After(2 * time.Second):
		t.Fatal("executor never started")
	}

	running := getRun(t, store, run.ID)
	if running.State != core.RunRunning {
		t.Fatalf("run state = %q, want %q", running.State, core.RunRunning)
	}

	begin := time.Now()
	if err := eng.Cancel(context.Background(), run.ID, attempt, running.Version); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	if elapsed := time.Since(begin); elapsed > time.Second {
		t.Errorf("Cancel took %v, want <= 1s", elapsed)
	}

	select {
	case <-exec.observedCancel:
	default:
		t.Error("executor never observed ctx cancellation")
	}

	got := getRun(t, store, run.ID)
	if got.State != core.RunCancelled {
		t.Fatalf("run state = %q, want %q", got.State, core.RunCancelled)
	}

	if err := <-startDone; err == nil {
		t.Error("Start returned nil, want an error reflecting the cancelled step")
	}
}

// TestSend_ConcurrentDifferentDecisions_ExactlyOneWins is a cross-review
// regression test (fix round 4, issue 3): two different decisions sent
// concurrently for the same run/gate/attempt must resolve to exactly
// one winner, never both being delivered.
func TestSend_ConcurrentDifferentDecisions_ExactlyOneWins(t *testing.T) {
	eng, store := newTestEngine(t, &fakeExecutor{result: core.StepResult{Status: core.StepSucceeded}})
	run := createRun(t, store, "run-concurrent-conflict")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}

	startDone := make(chan error, 1)
	go func() { startDone <- eng.Start(context.Background(), run.ID, attempt, "g1") }()
	if err := <-startDone; err != nil {
		t.Fatalf("Start: %v", err)
	}

	var wg sync.WaitGroup
	results := make([]error, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		results[0] = eng.Send(context.Background(), run.ID, "g1", string(attempt.ID), "alice", true)
	}()
	go func() {
		defer wg.Done()
		results[1] = eng.Send(context.Background(), run.ID, "g1", string(attempt.ID), "bob", false)
	}()
	wg.Wait()

	wins, losses := 0, 0
	for _, err := range results {
		switch {
		case err == nil:
			wins++
		case errors.Is(err, engine.ErrNoMatchingWait):
			losses++
		default:
			t.Fatalf("Send: unexpected error %v", err)
		}
	}
	if wins != 1 || losses != 1 {
		t.Fatalf("wins=%d losses=%d, want exactly one of each", wins, losses)
	}

	deadline := time.Now().Add(2 * time.Second)
	var final core.Run
	for {
		final = getRun(t, store, run.ID)
		if final.State.IsTerminal() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("run state = %q, want a terminal state", final.State)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestSend_ConcurrentExactDuplicates_OneCounted is a cross-review
// regression test (fix round 4, issue 3): two calls to Send with the
// exact same decision, racing, must both succeed (nil), and the
// decision must be counted exactly once.
func TestSend_ConcurrentExactDuplicates_OneCounted(t *testing.T) {
	root := t.TempDir()
	store, err := sqlite.Open(context.Background(), sqlite.WithRoot(root))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	eng, err := engine.Open(context.Background(), root, store, &fakeExecutor{result: core.StepResult{Status: core.StepSucceeded}})
	if err != nil {
		t.Fatalf("engine.Open: %v", err)
	}
	defer func() { _ = eng.Close() }()

	run := createRun(t, store, "run-concurrent-duplicate")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}

	startDone := make(chan error, 1)
	go func() { startDone <- eng.Start(context.Background(), run.ID, attempt, "g1") }()
	if err := <-startDone; err != nil {
		t.Fatalf("Start: %v", err)
	}

	var wg sync.WaitGroup
	results := make([]error, 2)
	wg.Add(2)
	for i := range 2 {
		go func(i int) {
			defer wg.Done()
			results[i] = eng.Send(context.Background(), run.ID, "g1", string(attempt.ID), "alice", true)
		}(i)
	}
	wg.Wait()

	for i, err := range results {
		if err != nil {
			t.Errorf("Send[%d]: err = %v, want nil", i, err)
		}
	}

	deadline := time.Now().Add(2 * time.Second)
	for {
		got := getRun(t, store, run.ID)
		if got.State == core.RunSucceeded {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("run state = %q, want %q", got.State, core.RunSucceeded)
		}
		time.Sleep(5 * time.Millisecond)
	}

	if n := countCheckAttempts(t, root, run.ID, "approval:g1", string(attempt.ID)); n != 1 {
		t.Errorf("check_attempts rows for approval:g1 = %d, want 1", n)
	}
}

// TestSend_ReservedButUndelivered_RecoveredOnRecover is a cross-review
// regression test (fix round 4, issue 3): a decision reserved (Send's
// first, atomic write) but never actually delivered to DBOS -- the
// crash gap between reserving and sending -- must be redelivered by a
// later Recover, not silently lost.
func TestSend_ReservedButUndelivered_RecoveredOnRecover(t *testing.T) {
	root := t.TempDir()
	store, err := sqlite.Open(context.Background(), sqlite.WithRoot(root))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}

	eng1, err := engine.Open(context.Background(), root, store, &fakeExecutor{result: core.StepResult{Status: core.StepSucceeded}})
	if err != nil {
		t.Fatalf("engine.Open (eng1): %v", err)
	}
	run := createRun(t, store, "run-reserved-undelivered")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}

	startDone := make(chan error, 1)
	go func() { startDone <- eng1.Start(context.Background(), run.ID, attempt, "g1") }()
	if err := <-startDone; err != nil {
		t.Fatalf("Start: %v", err)
	}
	waiting := getRun(t, store, run.ID)
	if waiting.State != core.RunWaitingApproval {
		t.Fatalf("run state = %q, want %q", waiting.State, core.RunWaitingApproval)
	}

	// Simulate a crash between Send's reservation commit and its DBOS
	// delivery: reserve the decision directly, without ever delivering
	// it.
	reserved, err := engine.ReserveDecisionForTest(context.Background(), eng1, string(attempt.ID), "alice", true)
	if err != nil {
		t.Fatalf("ReserveDecisionForTest: %v", err)
	}
	if !reserved {
		t.Fatal("ReserveDecisionForTest: reserved = false, want true")
	}
	if err := eng1.Close(); err != nil {
		t.Fatalf("Close (eng1): %v", err)
	}

	eng2, err := engine.Open(context.Background(), root, store, &fakeExecutor{result: core.StepResult{Status: core.StepSucceeded}})
	if err != nil {
		t.Fatalf("engine.Open (eng2): %v", err)
	}
	defer func() { _ = eng2.Close() }()

	if err := eng2.Recover(context.Background()); err != nil {
		t.Fatalf("Recover: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for {
		got := getRun(t, store, run.ID)
		if got.State == core.RunSucceeded {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("run state = %q, want %q", got.State, core.RunSucceeded)
		}
		time.Sleep(5 * time.Millisecond)
	}

	if n := countCheckAttempts(t, root, run.ID, "approval:g1", string(attempt.ID)); n != 1 {
		t.Errorf("check_attempts rows for approval:g1 = %d, want 1", n)
	}
}
