package sqlite_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/store/sqlite"
)

func TestUpdateRunState_InvalidTransitionReturnsTypedError(t *testing.T) {
	root := t.TempDir()
	store, err := sqlite.Open(context.Background(), sqlite.WithRoot(root))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = store.Close() }()

	run := core.Run{
		ID:        "run-1",
		Factory:   "example-factory",
		State:     core.RunQueued,
		CreatedAt: time.Now().UTC().Truncate(time.Second),
		Version:   1,
	}
	err = store.WithTx(context.Background(), func(tx core.StoreTx) error {
		return tx.CreateRun(context.Background(), run)
	})
	if err != nil {
		t.Fatalf("CreateRun: %v", err)
	}

	err = store.WithTx(context.Background(), func(tx core.StoreTx) error {
		return tx.UpdateRunState(context.Background(), run.ID, run.Version, core.RunSucceeded)
	})
	var invalidErr *core.InvalidTransitionError
	if err == nil || !asInvalidTransition(err, &invalidErr) {
		t.Fatalf("UpdateRunState error = %v, want *core.InvalidTransitionError", err)
	}
	if invalidErr.From != core.RunQueued || invalidErr.To != core.RunSucceeded {
		t.Errorf("InvalidTransitionError = %+v, want From=%s To=%s", invalidErr, core.RunQueued, core.RunSucceeded)
	}

	var got core.Run
	err = store.WithTx(context.Background(), func(tx core.StoreTx) error {
		var err error
		got, err = tx.GetRun(context.Background(), run.ID)
		return err
	})
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	if got.State != core.RunQueued || got.Version != run.Version {
		t.Errorf("after failed UpdateRunState, run = %+v, want State=%s Version=%d", got, core.RunQueued, run.Version)
	}
}

func asInvalidTransition(err error, target **core.InvalidTransitionError) bool {
	ite, ok := err.(*core.InvalidTransitionError)
	if !ok {
		return false
	}
	*target = ite
	return true
}

func TestRecordAttemptIntent_RepeatIsNoopRowCount(t *testing.T) {
	root := t.TempDir()
	store, err := sqlite.Open(context.Background(), sqlite.WithRoot(root))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = store.Close() }()

	run := core.Run{
		ID:        "run-1",
		Factory:   "example-factory",
		State:     core.RunQueued,
		CreatedAt: time.Now().UTC().Truncate(time.Second),
		Version:   1,
	}
	err = store.WithTx(context.Background(), func(tx core.StoreTx) error {
		return tx.CreateRun(context.Background(), run)
	})
	if err != nil {
		t.Fatalf("CreateRun: %v", err)
	}

	attempt := core.Attempt{
		ID:         core.NewAttemptID(),
		BaseCommit: "0123456789012345678901234567890123456789",
		StartedAt:  time.Now().UTC().Truncate(time.Second),
	}

	for i := 0; i < 2; i++ {
		err = store.WithTx(context.Background(), func(tx core.StoreTx) error {
			return tx.RecordAttemptIntent(context.Background(), run.ID, attempt)
		})
		if err != nil {
			t.Fatalf("RecordAttemptIntent (call %d): %v", i+1, err)
		}
	}

	db, err := sql.Open("sqlite", filepath.Join(root, "onrise.db"))
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}
	defer func() { _ = db.Close() }()

	var count int
	if err := db.QueryRow("SELECT COUNT(*) FROM attempts WHERE id = ?", string(attempt.ID)).Scan(&count); err != nil {
		t.Fatalf("count attempts: %v", err)
	}
	if count != 1 {
		t.Errorf("attempts row count = %d, want 1", count)
	}
}
