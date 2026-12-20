package engine_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/engine"
	"github.com/onrise-factory/runtime/internal/store/sqlite"
)

// TestOpen_SharesSQLiteFileWithStore proves AC7: the engine and the Store
// use one SQLite file, each with its own table set.
func TestOpen_SharesSQLiteFileWithStore(t *testing.T) {
	root := t.TempDir()

	store, err := sqlite.Open(context.Background(), sqlite.WithRoot(root))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}

	exec := &fakeExecutor{result: core.StepResult{Status: core.StepSucceeded}}
	eng, err := engine.Open(context.Background(), root, store, exec)
	if err != nil {
		t.Fatalf("engine.Open: %v", err)
	}
	defer func() { _ = eng.Close() }()

	run := core.Run{ID: "run-shared", Factory: "f", State: core.RunQueued, CreatedAt: time.Now().UTC(), Version: 1}
	if err := store.WithTx(context.Background(), func(tx core.StoreTx) error { return tx.CreateRun(context.Background(), run) }); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	attempt := core.Attempt{ID: core.NewAttemptID(), BaseCommit: "", StartedAt: time.Now().UTC()}
	if err := eng.Start(context.Background(), run.ID, attempt, ""); err != nil {
		t.Fatalf("Start: %v", err)
	}

	dbPath := filepath.Join(root, "onrise.db")
	raw, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}
	defer func() { _ = raw.Close() }()

	names, err := tableNames(raw)
	if err != nil {
		t.Fatalf("list tables: %v", err)
	}

	var sawDBOS, sawStoreMigrations bool
	for _, n := range names {
		if strings.HasPrefix(n, "dbos_") || strings.HasPrefix(n, "dbos.") {
			sawDBOS = true
		}
		if n == "schema_migrations" {
			sawStoreMigrations = true
		}
	}
	if !sawDBOS {
		t.Errorf("sqlite_master has no dbos_%%-prefixed table among %v", names)
	}
	if !sawStoreMigrations {
		t.Errorf("sqlite_master has no schema_migrations table among %v", names)
	}
}

func tableNames(db *sql.DB) ([]string, error) {
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type = 'table'`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		names = append(names, n)
	}
	return names, rows.Err()
}
