package engine_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/engine"
	"github.com/onrise-factory/runtime/internal/store/sqlite"
)

// TestBindManagedAttempt_PersistsMarkerAndGenerationAtomically proves the
// first approved Factory #100 Gate 2 slice: an explicit managed marker and
// generation binding, once bound, is durably readable back from this
// attempt's own bookkeeping row.
func TestBindManagedAttempt_PersistsMarkerAndGenerationAtomically(t *testing.T) {
	eng, store := newTestEngine(t, &countedExecutor{})
	run := createRun(t, store, "managed-bind")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}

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

// TestBindManagedAttempt_MissingProofFailsClosed proves a managed binding
// requested with no generation to bind (the zero value) is refused, not
// silently treated as a legacy attempt and not partially persisted.
func TestBindManagedAttempt_MissingProofFailsClosed(t *testing.T) {
	eng, store := newTestEngine(t, &countedExecutor{})
	run := createRun(t, store, "managed-missing-proof")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}

	err := engine.BindManagedAttemptForTest(context.Background(), eng, run.ID, attempt, 0)
	if !errors.Is(err, engine.ErrManagedProofRequired) {
		t.Fatalf("error = %v, want ErrManagedProofRequired", err)
	}
	if _, err := engine.RunIDForAttemptForTest(context.Background(), eng, string(attempt.ID)); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("row after rejected bind: err = %v, want sql.ErrNoRows", err)
	}
}

// TestBindManagedAttempt_RejectsRebindingToConflictingGeneration proves a
// managed attempt's generation binding is never replaced once persisted:
// a second bind for the same attempt, with a stale or conflicting
// generation, fails closed and leaves the original binding untouched.
func TestBindManagedAttempt_RejectsRebindingToConflictingGeneration(t *testing.T) {
	eng, store := newTestEngine(t, &countedExecutor{})
	run := createRun(t, store, "managed-rebind")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}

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

// TestBindManagedAttempt_RejectsBindingOverLegacyRow proves a legacy
// attempt row (the kind Start's current production path writes today) is
// never silently promoted to managed: binding over one fails closed and
// the legacy row is left exactly as it was.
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

// TestRecordIntentOnlyAttempt_NeverDowngradesManagedRow proves the
// reverse direction of the same guarantee: this package's own legacy
// bookkeeping write can never downgrade or clear an already-managed
// attempt's marker and generation, even if it is ever re-executed for
// the same attempt ID.
func TestRecordIntentOnlyAttempt_NeverDowngradesManagedRow(t *testing.T) {
	eng, store := newTestEngine(t, &countedExecutor{})
	run := createRun(t, store, "managed-then-legacy")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}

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

// TestBindManagedAttempt_FailedWriteLeavesNoRow proves a write that never
// lands (here, a context already cancelled before the call) never leaves
// a partially persisted managed attempt: either the single insert that
// carries both the marker and the generation lands, or nothing about this
// attempt is recorded at all.
func TestBindManagedAttempt_FailedWriteLeavesNoRow(t *testing.T) {
	eng, store := newTestEngine(t, &countedExecutor{})
	run := createRun(t, store, "managed-failed-write")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := engine.BindManagedAttemptForTest(ctx, eng, run.ID, attempt, 5); err == nil {
		t.Fatal("bind with cancelled context: want error, got nil")
	}

	if _, err := engine.RunIDForAttemptForTest(context.Background(), eng, string(attempt.ID)); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("row after failed write: err = %v, want sql.ErrNoRows", err)
	}
}

// TestEngineReopen_PreservesManagedBinding proves a managed attempt's
// marker and generation survive a process restart: a fresh Engine opened
// against the same home directory reads back exactly what the previous
// one bound, unaffected by this package's own idempotent table setup
// running again on the reopened database.
func TestEngineReopen_PreservesManagedBinding(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	store, err := sqlite.Open(ctx, sqlite.WithRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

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
