package engine_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/engine"
	"github.com/onrise-factory/runtime/internal/store/sqlite"
)

func countCheckAttempts(t *testing.T, root, runID, name, attemptID string) int {
	t.Helper()
	raw, err := sql.Open("sqlite", filepath.Join(root, "onrise.db"))
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}
	defer func() { _ = raw.Close() }()

	var n int
	err = raw.QueryRow(`SELECT COUNT(*) FROM check_attempts WHERE run_id = ? AND name = ? AND attempt = ?`, runID, name, attemptID).Scan(&n)
	if err != nil {
		t.Fatalf("count check_attempts: %v", err)
	}
	return n
}

// TestSend_DuplicateDecision_IsIdempotent is a holdout regression test
// (S06): delivering the exact same decision (run, gate, attempt,
// approver, approved) a second time, after the run has already reached
// a terminal state from the first delivery, must return nil and change
// nothing — no run state or version change, and no second
// check_attempts row for the same (name, attempt).
func TestSend_DuplicateDecision_IsIdempotent(t *testing.T) {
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

	run := createRun(t, store, "run-s06")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}

	startDone := make(chan error, 1)
	go func() { startDone <- eng.Start(context.Background(), run.ID, attempt, "g1") }()
	if err := <-startDone; err != nil {
		t.Fatalf("Start: %v", err)
	}

	if err := eng.Send(context.Background(), run.ID, "g1", string(attempt.ID), "alice", true); err != nil {
		t.Fatalf("Send (first): %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	var succeeded core.Run
	for {
		succeeded = getRun(t, store, run.ID)
		if succeeded.State == core.RunSucceeded {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("run state = %q, want %q", succeeded.State, core.RunSucceeded)
		}
		time.Sleep(5 * time.Millisecond)
	}

	checkName := "approval:g1"
	before := countCheckAttempts(t, root, run.ID, checkName, string(attempt.ID))
	if before != 1 {
		t.Fatalf("check_attempts rows before duplicate = %d, want 1", before)
	}

	if err := eng.Send(context.Background(), run.ID, "g1", string(attempt.ID), "alice", true); err != nil {
		t.Fatalf("Send (duplicate): err = %v, want nil", err)
	}

	after := getRun(t, store, run.ID)
	if after.State != succeeded.State || after.Version != succeeded.Version {
		t.Errorf("run changed after duplicate Send: before = %+v, after = %+v", succeeded, after)
	}
	afterCount := countCheckAttempts(t, root, run.ID, checkName, string(attempt.ID))
	if afterCount != 1 {
		t.Errorf("check_attempts rows after duplicate = %d, want unchanged 1", afterCount)
	}
}

// TestCancel_TerminalRun_IsNoOp is a holdout regression test (S07):
// Cancel on a run that has already reached a terminal state (succeeded,
// failed or cancelled) must be a no-op returning nil, with no run state
// or version change — matching harness.Engine.Cancel's contract.
func TestCancel_TerminalRun_IsNoOp(t *testing.T) {
	eng, store := newTestEngine(t, &fakeExecutor{result: core.StepResult{Status: core.StepSucceeded}})
	run := createRun(t, store, "run-s07")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}

	if err := eng.Start(context.Background(), run.ID, attempt, ""); err != nil {
		t.Fatalf("Start: %v", err)
	}

	succeeded := getRun(t, store, run.ID)
	if succeeded.State != core.RunSucceeded {
		t.Fatalf("run state = %q, want %q", succeeded.State, core.RunSucceeded)
	}

	if err := eng.Cancel(context.Background(), run.ID, attempt, succeeded.Version); err != nil {
		t.Fatalf("Cancel on terminal run: err = %v, want nil", err)
	}

	after := getRun(t, store, run.ID)
	if after.State != succeeded.State || after.Version != succeeded.Version {
		t.Errorf("run changed after Cancel on a terminal run: before = %+v, after = %+v", succeeded, after)
	}
}
