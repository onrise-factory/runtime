package engine_test

import (
	"context"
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
