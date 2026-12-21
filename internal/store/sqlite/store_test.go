package sqlite

import (
	"context"
	"github.com/onrise-factory/runtime/internal/core"
	"testing"
	"time"
)

func TestSandboxStartRoundTrip(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, WithRoot(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	}()
	stamp := time.Now().UTC().Truncate(time.Microsecond)
	err = store.WithTx(ctx, func(tx core.StoreTx) error {
		if err := tx.CreateRun(ctx, core.Run{ID: "run-sbx", Factory: "test", CreatedAt: stamp}); err != nil {
			return err
		}
		if err := tx.RecordAttemptIntent(ctx, "run-sbx", core.Attempt{ID: "attempt-sbx", StartedAt: stamp}); err != nil {
			return err
		}
		if err := tx.RecordAttemptIntent(ctx, "run-sbx", core.Attempt{ID: "attempt-host", StartedAt: stamp}); err != nil {
			return err
		}
		return tx.SetSandboxStartedAt(ctx, "attempt-sbx", stamp)
	})
	if err != nil {
		t.Fatal(err)
	}
	var got, host *string
	if err := store.db.QueryRowContext(ctx, "SELECT sandbox_started_at FROM attempts WHERE id = ?", "attempt-sbx").Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got == nil || *got != stamp.Format(time.RFC3339Nano) {
		t.Fatalf("stored %v, want %s", got, stamp)
	}
	if err := store.db.QueryRowContext(ctx, "SELECT sandbox_started_at FROM attempts WHERE id = ?", "attempt-host").Scan(&host); err != nil {
		t.Fatal(err)
	}
	if host != nil {
		t.Fatalf("host start = %v, want null", *host)
	}
}

// TestOpen_PragmasSetCorrectly is an internal test (package sqlite, not
// sqlite_test) so it can read pragmas through the Store's own unexported
// *sql.DB, per design.md's orchestrator revision: no exported accessor is
// added only for this check.
func TestOpen_PragmasSetCorrectly(t *testing.T) {
	store, err := Open(context.Background(), WithRoot(t.TempDir()))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = store.Close() }()

	var journalMode string
	if err := store.db.QueryRow("PRAGMA journal_mode").Scan(&journalMode); err != nil {
		t.Fatalf("PRAGMA journal_mode: %v", err)
	}
	if journalMode != "wal" {
		t.Errorf("journal_mode = %q, want %q", journalMode, "wal")
	}

	var busyTimeout int
	if err := store.db.QueryRow("PRAGMA busy_timeout").Scan(&busyTimeout); err != nil {
		t.Fatalf("PRAGMA busy_timeout: %v", err)
	}
	if busyTimeout < 5000 {
		t.Errorf("busy_timeout = %d, want >= 5000", busyTimeout)
	}

	var foreignKeys int
	if err := store.db.QueryRow("PRAGMA foreign_keys").Scan(&foreignKeys); err != nil {
		t.Fatalf("PRAGMA foreign_keys: %v", err)
	}
	if foreignKeys != 1 {
		t.Errorf("foreign_keys = %d, want 1", foreignKeys)
	}
}
