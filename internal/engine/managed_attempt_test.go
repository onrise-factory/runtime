package engine_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/engine"
)

func setupManaged(t *testing.T, runName string) (eng *engine.Engine, store core.Store, run core.Run, attempt core.Attempt) {
	t.Helper()
	eng, store = newTestEngine(t, &countedExecutor{})
	run = createRun(t, store, runName)
	attempt = core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	return eng, store, run, attempt
}

func TestBindManagedAttempt_PersistsMarkerAndGenerationAtomically(t *testing.T) {
	eng, _, run, attempt := setupManaged(t, "managed-bind")

	if err := engine.BindManagedAttemptForTest(context.Background(), eng, run.ID, attempt, 7); err != nil {
		t.Fatalf("BindManagedAttemptForTest: %v", err)
	}

	managed, generation, err := engine.ManagedAttemptForTest(context.Background(), eng, string(attempt.ID))
	if err != nil {
		t.Fatalf("ManagedAttemptForTest: %v", err)
	}
	if !managed {
		t.Fatal("managed = false, want true")
	}
	if generation != 7 {
		t.Fatalf("generation = %d, want 7", generation)
	}
}

func TestBindManagedAttempt_MissingProofFailsClosed(t *testing.T) {
	eng, _, run, attempt := setupManaged(t, "managed-missing-proof")

	err := engine.BindManagedAttemptForTest(context.Background(), eng, run.ID, attempt, 0)
	if !errors.Is(err, engine.ErrManagedProofRequired) {
		t.Fatalf("error = %v, want ErrManagedProofRequired", err)
	}
	if _, err := engine.RunIDForAttemptForTest(context.Background(), eng, string(attempt.ID)); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("row after rejected bind: err = %v, want sql.ErrNoRows", err)
	}
}

func TestBindManagedAttempt_RejectsRebindingToConflictingGeneration(t *testing.T) {
	eng, _, run, attempt := setupManaged(t, "managed-rebind")

	if err := engine.BindManagedAttemptForTest(context.Background(), eng, run.ID, attempt, 3); err != nil {
		t.Fatalf("first bind: %v", err)
	}
	err := engine.BindManagedAttemptForTest(context.Background(), eng, run.ID, attempt, 4)
	if !errors.Is(err, engine.ErrManagedAttemptConflict) {
		t.Fatalf("rebind error = %v, want ErrManagedAttemptConflict", err)
	}

	managed, generation, err := engine.ManagedAttemptForTest(context.Background(), eng, string(attempt.ID))
	if err != nil {
		t.Fatalf("ManagedAttemptForTest: %v", err)
	}
	if !managed || generation != 3 {
		t.Fatalf("managed=%v generation=%d, want managed=true generation=3 (unchanged)", managed, generation)
	}
}

func TestBindManagedAttempt_RejectsBindingOverLegacyRow(t *testing.T) {
	eng, store := newTestEngine(t, &countedExecutor{})
	run := createRun(t, store, "legacy-row")
	attempt := core.Attempt{ID: core.NewAttemptID(), BaseCommit: "deadbeef", StartedAt: time.Now().UTC()}

	if err := engine.RecordIntentOnlyAttemptForTest(eng, run.ID, attempt); err != nil {
		t.Fatalf("RecordIntentOnlyAttemptForTest: %v", err)
	}

	err := engine.BindManagedAttemptForTest(context.Background(), eng, run.ID, attempt, 9)
	if !errors.Is(err, engine.ErrManagedAttemptConflict) {
		t.Fatalf("bind over legacy row error = %v, want ErrManagedAttemptConflict", err)
	}

	managed, generation, err := engine.ManagedAttemptForTest(context.Background(), eng, string(attempt.ID))
	if err != nil {
		t.Fatalf("ManagedAttemptForTest: %v", err)
	}
	if managed || generation != 0 {
		t.Fatalf("managed=%v generation=%d, want unmanaged legacy row unchanged", managed, generation)
	}
	gotBase, err := engine.BaseCommitForAttemptForTest(context.Background(), eng, string(attempt.ID))
	if err != nil {
		t.Fatalf("BaseCommitForAttemptForTest: %v", err)
	}
	if gotBase != "deadbeef" {
		t.Fatalf("base commit = %q, want unchanged %q", gotBase, "deadbeef")
	}
}

func TestRecordIntentOnlyAttempt_NeverDowngradesManagedRow(t *testing.T) {
	eng, _, run, attempt := setupManaged(t, "managed-then-legacy")

	if err := engine.BindManagedAttemptForTest(context.Background(), eng, run.ID, attempt, 11); err != nil {
		t.Fatalf("bind: %v", err)
	}
	if err := engine.RecordIntentOnlyAttemptForTest(eng, run.ID, attempt); err != nil {
		t.Fatalf("RecordIntentOnlyAttemptForTest over managed row: %v", err)
	}

	managed, generation, err := engine.ManagedAttemptForTest(context.Background(), eng, string(attempt.ID))
	if err != nil {
		t.Fatalf("ManagedAttemptForTest: %v", err)
	}
	if !managed || generation != 11 {
		t.Fatalf("managed=%v generation=%d, want managed=true generation=11 (unchanged)", managed, generation)
	}
}

func TestBindManagedAttempt_FailedWriteLeavesNoRow(t *testing.T) {
	eng, _, run, attempt := setupManaged(t, "managed-failed-write")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := engine.BindManagedAttemptForTest(ctx, eng, run.ID, attempt, 5); err == nil {
		t.Fatal("bind with cancelled context: want error, got nil")
	}

	if _, err := engine.RunIDForAttemptForTest(context.Background(), eng, string(attempt.ID)); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("row after failed write: err = %v, want sql.ErrNoRows", err)
	}
}

func TestEngineReopen_PreservesManagedBinding(t *testing.T) {
	ctx := context.Background()
	root, store := openRootedStore(t)

	first, err := engine.Open(ctx, root, store, &countedExecutor{})
	if err != nil {
		t.Fatal(err)
	}
	run := createRun(t, store, "managed-reopen")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	if err := engine.BindManagedAttemptForTest(ctx, first, run.ID, attempt, 42); err != nil {
		t.Fatalf("bind: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	second, err := engine.Open(ctx, root, store, &countedExecutor{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = second.Close() })

	managed, generation, err := engine.ManagedAttemptForTest(ctx, second, string(attempt.ID))
	if err != nil {
		t.Fatalf("ManagedAttemptForTest after reopen: %v", err)
	}
	if !managed || generation != 42 {
		t.Fatalf("managed=%v generation=%d after reopen, want managed=true generation=42", managed, generation)
	}
}
