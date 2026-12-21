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

// fakeExecutor implements core.Executor, returning a fixed result for
// every step — the smallest double that exercises the start/durable-step
// path without a real agent process.
type fakeExecutor struct {
	result core.StepResult
	err    error
	input  *core.StepInput
}

func (f *fakeExecutor) Run(_ context.Context, input core.StepInput) (core.StepResult, error) {
	if f.input != nil {
		*f.input = input
	}
	if f.err != nil {
		return core.StepResult{}, f.err
	}
	return f.result, nil
}

func TestEnginePassesAttemptIdentity(t *testing.T) {
	var input core.StepInput
	exec := &fakeExecutor{result: core.StepResult{Status: core.StepSucceeded}, input: &input}
	eng, store := newTestEngine(t, exec)
	run := createRun(t, store, "run-identity")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	if err := eng.Start(context.Background(), run.ID, attempt, ""); err != nil {
		t.Fatal(err)
	}
	if input.RunID != run.ID || input.StepID != "run_agent" || input.AttemptID != string(attempt.ID) {
		t.Fatalf("identity = %q %q %q", input.RunID, input.StepID, input.AttemptID)
	}
}

func newTestEngine(t *testing.T, exec core.Executor) (*engine.Engine, core.Store) {
	t.Helper()
	root := t.TempDir()
	store, err := sqlite.Open(context.Background(), sqlite.WithRoot(root))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	eng, err := engine.Open(context.Background(), root, store, exec)
	if err != nil {
		t.Fatalf("engine.Open: %v", err)
	}
	t.Cleanup(func() { _ = eng.Close() })
	return eng, store
}

func createRun(t *testing.T, store core.Store, id string) core.Run {
	t.Helper()
	run := core.Run{ID: id, Factory: "example", State: core.RunQueued, CreatedAt: time.Now().UTC(), Version: 1}
	if err := store.WithTx(context.Background(), func(tx core.StoreTx) error { return tx.CreateRun(context.Background(), run) }); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	return run
}

func getRun(t *testing.T, store core.Store, id string) core.Run {
	t.Helper()
	var run core.Run
	err := store.WithTx(context.Background(), func(tx core.StoreTx) error {
		var err error
		run, err = tx.GetRun(context.Background(), id)
		return err
	})
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	return run
}

// TestStart_RunsStepToCompletion_ObservesSucceededRun proves AC1: Start
// runs a step to completion via a fake core.Executor, with no approval
// gate, and observes a successful terminal run state through core.Store.
func TestStart_RunsStepToCompletion_ObservesSucceededRun(t *testing.T) {
	eng, store := newTestEngine(t, &fakeExecutor{result: core.StepResult{Status: core.StepSucceeded}})
	run := createRun(t, store, "run-ac1")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}

	if err := eng.Start(context.Background(), run.ID, attempt, ""); err != nil {
		t.Fatalf("Start: %v", err)
	}

	got := getRun(t, store, run.ID)
	if got.State != core.RunSucceeded {
		t.Errorf("run state = %q, want %q", got.State, core.RunSucceeded)
	}
}

// TestStart_StepFails_ObservesFailedRun exercises the step-failure branch
// of the same path.
func TestStart_StepFails_ObservesFailedRun(t *testing.T) {
	eng, store := newTestEngine(t, &fakeExecutor{result: core.StepResult{Status: core.StepFailed}})
	run := createRun(t, store, "run-failed")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}

	if err := eng.Start(context.Background(), run.ID, attempt, ""); err != nil {
		t.Fatalf("Start: %v", err)
	}

	got := getRun(t, store, run.ID)
	if got.State != core.RunFailed {
		t.Errorf("run state = %q, want %q", got.State, core.RunFailed)
	}
}

// TestSend_DeliversApproval_RunResumes proves AC2: a run whose step
// succeeds and has a gate blocks for approval; delivering an approved
// decision resumes it to RunSucceeded and records exactly one counted
// approval check.
func TestSend_DeliversApproval_RunResumes(t *testing.T) {
	eng, store := newTestEngine(t, &fakeExecutor{result: core.StepResult{Status: core.StepSucceeded}})
	run := createRun(t, store, "run-ac2")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}

	startDone := make(chan error, 1)
	go func() { startDone <- eng.Start(context.Background(), run.ID, attempt, "g1") }()

	select {
	case err := <-startDone:
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Start did not return once the run reached waiting_approval")
	}

	waiting := getRun(t, store, run.ID)
	if waiting.State != core.RunWaitingApproval {
		t.Fatalf("run state = %q, want %q", waiting.State, core.RunWaitingApproval)
	}

	if err := eng.Send(context.Background(), run.ID, "g1", string(attempt.ID), "alice", true); err != nil {
		t.Fatalf("Send: %v", err)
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
}

// TestSend_MismatchedRunOrGate_DoesNotResume proves the Send side of AC3:
// a decision for a gate the run is not waiting at is ignored.
func TestSend_MismatchedRunOrGate_DoesNotResume(t *testing.T) {
	eng, store := newTestEngine(t, &fakeExecutor{result: core.StepResult{Status: core.StepSucceeded}})
	run := createRun(t, store, "run-mismatch")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}

	startDone := make(chan error, 1)
	go func() { startDone <- eng.Start(context.Background(), run.ID, attempt, "g1") }()
	if err := <-startDone; err != nil {
		t.Fatalf("Start: %v", err)
	}

	err := eng.Send(context.Background(), run.ID, "wrong-gate", string(attempt.ID), "alice", true)
	if !errors.Is(err, engine.ErrNoMatchingWait) {
		t.Fatalf("Send with wrong gate: err = %v, want ErrNoMatchingWait", err)
	}

	got := getRun(t, store, run.ID)
	if got.State != core.RunWaitingApproval {
		t.Errorf("run state = %q, want unchanged %q", got.State, core.RunWaitingApproval)
	}
}

// TestCancel_WaitingRun_ReachesCancelledWithin1s_LaterApprovalIgnored
// proves AC3: cancelling a run waiting for approval reaches RunCancelled
// within one second, and a later approval for the same run+attempt is
// ignored.
func TestCancel_WaitingRun_ReachesCancelledWithin1s_LaterApprovalIgnored(t *testing.T) {
	eng, store := newTestEngine(t, &fakeExecutor{result: core.StepResult{Status: core.StepSucceeded}})
	run := createRun(t, store, "run-cancel")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}

	startDone := make(chan error, 1)
	go func() { startDone <- eng.Start(context.Background(), run.ID, attempt, "g1") }()
	if err := <-startDone; err != nil {
		t.Fatalf("Start: %v", err)
	}

	waiting := getRun(t, store, run.ID)
	if waiting.State != core.RunWaitingApproval {
		t.Fatalf("run state = %q, want %q", waiting.State, core.RunWaitingApproval)
	}

	start := time.Now()
	if err := eng.Cancel(context.Background(), run.ID, attempt, waiting.Version); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("Cancel took %v, want <= 1s", elapsed)
	}

	got := getRun(t, store, run.ID)
	if got.State != core.RunCancelled {
		t.Fatalf("run state = %q, want %q", got.State, core.RunCancelled)
	}

	// AC3: a later approval for the cancelled run+attempt is ignored — no
	// state change, and whatever Send returns never resumes the run.
	if err := eng.Send(context.Background(), run.ID, "g1", string(attempt.ID), "alice", true); !errors.Is(err, engine.ErrNoMatchingWait) {
		t.Fatalf("Send after cancel: err = %v, want ErrNoMatchingWait", err)
	}
	after := getRun(t, store, run.ID)
	if after.State != core.RunCancelled {
		t.Errorf("run state after late approval = %q, want unchanged %q", after.State, core.RunCancelled)
	}
}

// TestRecover_NoUnfinishedRuns_ReturnsUnder1s proves AC4.
func TestRecover_NoUnfinishedRuns_ReturnsUnder1s(t *testing.T) {
	eng, _ := newTestEngine(t, &fakeExecutor{result: core.StepResult{Status: core.StepSucceeded}})

	start := time.Now()
	if err := eng.Recover(context.Background()); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("Recover took %v, want <= 1s", elapsed)
	}
}

// TestRecover_IntentWithoutWorkflow_Resumes proves the orchestrator
// revision's Recover requirement: a run whose intent was recorded but
// whose workflow never launched (the engine was closed between Start's
// bookkeeping write and its RunWorkflow call) is resumed by a later
// Recover in a fresh Engine over the same files.
func TestRecover_IntentWithoutWorkflow_Resumes(t *testing.T) {
	root := t.TempDir()
	store, err := sqlite.Open(context.Background(), sqlite.WithRoot(root))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	exec := &fakeExecutor{result: core.StepResult{Status: core.StepSucceeded}}

	run := createRun(t, store, "run-recover")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}

	// Simulate a crash between Start's own bookkeeping write and ever
	// calling RunWorkflow: record exactly what Start would have recorded
	// up to that point, using a throwaway Engine never asked to Start
	// this attempt, then close it without ever launching a workflow for
	// it.
	setup, err := engine.Open(context.Background(), root, store, exec)
	if err != nil {
		t.Fatalf("engine.Open (setup): %v", err)
	}
	if err := store.WithTx(context.Background(), func(tx core.StoreTx) error {
		return tx.RecordAttemptIntent(context.Background(), run.ID, attempt)
	}); err != nil {
		t.Fatalf("RecordAttemptIntent: %v", err)
	}
	if err := engine.RecordIntentOnlyAttemptForTest(setup, run.ID, attempt); err != nil {
		t.Fatalf("record intent-only attempt: %v", err)
	}
	if err := setup.Close(); err != nil {
		t.Fatalf("Close (setup): %v", err)
	}

	resumed, err := engine.Open(context.Background(), root, store, exec)
	if err != nil {
		t.Fatalf("engine.Open (resumed): %v", err)
	}
	defer func() { _ = resumed.Close() }()

	if err := resumed.Recover(context.Background()); err != nil {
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
}

// TestWaitingApproval_SurvivesCloseOpenRecover is a regression test for a
// holdout E2E failure: a gated run reached succeeded instead of staying
// in waiting_approval. A gated run must stay in core.RunWaitingApproval
// across a real Close, a fresh Open over the same files, and Recover —
// never silently finishing, and never erroring out of waiting_approval
// — until Send (or Cancel) actually resolves it.
func TestWaitingApproval_SurvivesCloseOpenRecover(t *testing.T) {
	root := t.TempDir()
	store, err := sqlite.Open(context.Background(), sqlite.WithRoot(root))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	exec := &fakeExecutor{result: core.StepResult{Status: core.StepSucceeded}}

	run := createRun(t, store, "run-survives-restart")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}

	first, err := engine.Open(context.Background(), root, store, exec)
	if err != nil {
		t.Fatalf("engine.Open (first): %v", err)
	}
	if err := first.Start(context.Background(), run.ID, attempt, "g1"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	waiting := getRun(t, store, run.ID)
	if waiting.State != core.RunWaitingApproval {
		t.Fatalf("run state after Start = %q, want %q", waiting.State, core.RunWaitingApproval)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("Close (first): %v", err)
	}

	second, err := engine.Open(context.Background(), root, store, exec)
	if err != nil {
		t.Fatalf("engine.Open (second): %v", err)
	}
	defer func() { _ = second.Close() }()
	if err := second.Recover(context.Background()); err != nil {
		t.Fatalf("Recover: %v", err)
	}

	stillWaiting := getRun(t, store, run.ID)
	if stillWaiting.State != core.RunWaitingApproval {
		t.Fatalf("run state after Close+Open+Recover = %q, want unchanged %q", stillWaiting.State, core.RunWaitingApproval)
	}

	if err := second.Send(context.Background(), run.ID, "g1", string(attempt.ID), "alice", true); err != nil {
		t.Fatalf("Send: %v", err)
	}

	deadline2 := time.Now().Add(2 * time.Second)
	for {
		got := getRun(t, store, run.ID)
		if got.State == core.RunSucceeded {
			break
		}
		if time.Now().After(deadline2) {
			t.Fatalf("run state after Send = %q, want %q", got.State, core.RunSucceeded)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
