package sqlite_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/store/sqlite"
)

func TestOpen_MigratesEmptyDatabaseUnderOneSecond(t *testing.T) {
	root := t.TempDir()

	start := time.Now()
	store, err := sqlite.Open(context.Background(), sqlite.WithRoot(root))
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = store.Close() }()

	if elapsed > time.Second {
		t.Errorf("Open took %s, want < 1s", elapsed)
	}

	if count := schemaMigrationsCount(t, root); count != 3 {
		t.Errorf("schema_migrations count = %d, want 3", count)
	}
	assertMigration0003(t, root)
}

// TestOpen_MigratesPreExistingEmptyFileUnderOneSecond covers AC5's other
// starting condition: not a missing path (the sibling test above) but a
// pre-existing, zero-byte database file — as sqlite itself would leave
// one after, say, a process that created the file but crashed before
// writing anything.
func TestOpen_MigratesPreExistingEmptyFileUnderOneSecond(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "onrise.db"), nil, 0o600); err != nil {
		t.Fatalf("WriteFile (pre-existing empty db): %v", err)
	}

	start := time.Now()
	store, err := sqlite.Open(context.Background(), sqlite.WithRoot(root))
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	if elapsed > time.Second {
		t.Errorf("Open took %s, want < 1s", elapsed)
	}
	countAfterFirstOpen := schemaMigrationsCount(t, root)
	if countAfterFirstOpen != 3 {
		t.Errorf("schema_migrations count = %d, want 3", countAfterFirstOpen)
	}
	assertMigration0003(t, root)
	schemaAfterFirstOpen := sqliteMasterSchema(t, root)

	store2, err := sqlite.Open(context.Background(), sqlite.WithRoot(root))
	if err != nil {
		t.Fatalf("Open (second): %v", err)
	}
	if err := store2.Close(); err != nil {
		t.Fatalf("Close (second): %v", err)
	}

	if countAfterSecondOpen := schemaMigrationsCount(t, root); countAfterSecondOpen != countAfterFirstOpen {
		t.Errorf("schema_migrations count changed on reopen: before=%d after=%d", countAfterFirstOpen, countAfterSecondOpen)
	}
	if schemaAfterSecondOpen := sqliteMasterSchema(t, root); schemaAfterSecondOpen != schemaAfterFirstOpen {
		t.Errorf("sqlite_master schema changed on reopen:\nbefore=%s\nafter=%s", schemaAfterFirstOpen, schemaAfterSecondOpen)
	}
}

func TestOpen_ReopenAppliesNothing(t *testing.T) {
	root := t.TempDir()

	store, err := sqlite.Open(context.Background(), sqlite.WithRoot(root))
	if err != nil {
		t.Fatalf("Open (first): %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	countBefore := schemaMigrationsCount(t, root)
	schemaBefore := sqliteMasterSchema(t, root)

	store2, err := sqlite.Open(context.Background(), sqlite.WithRoot(root))
	if err != nil {
		t.Fatalf("Open (second): %v", err)
	}
	if err := store2.Close(); err != nil {
		t.Fatalf("Close (second): %v", err)
	}

	countAfter := schemaMigrationsCount(t, root)
	schemaAfter := sqliteMasterSchema(t, root)

	if countAfter != countBefore {
		t.Errorf("schema_migrations count changed: before=%d after=%d", countBefore, countAfter)
	}
	if schemaAfter != schemaBefore {
		t.Errorf("sqlite_master schema changed:\nbefore=%s\nafter=%s", schemaBefore, schemaAfter)
	}
}

func TestOpen_NewerSchemaRejected(t *testing.T) {
	root := t.TempDir()

	store, err := sqlite.Open(context.Background(), sqlite.WithRoot(root))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	insertFutureMigrationRow(t, root)

	_, err = sqlite.Open(context.Background(), sqlite.WithRoot(root))
	if err == nil {
		t.Fatal("Open: want error, got nil")
	}
	if !errors.Is(err, sqlite.ErrNewerSchema) {
		t.Errorf("Open error = %v, want errors.Is(err, ErrNewerSchema)", err)
	}
	if got := err.Error(); !strings.Contains(got, "database was created by a newer onrise") {
		t.Errorf("Open error text = %q, want it to contain %q", got, "database was created by a newer onrise")
	}
}

// TestOpen_AppliesMigration0002 covers AC6 and the orchestrator pin:
// a schema-1 database (migration 0001 only, holding one pre-existing
// run) migrates to 0002 and that run reads back with SandboxLevel ==
// 0, the column's NOT NULL DEFAULT 0.
func TestOpen_AppliesMigration0002(t *testing.T) {
	root := t.TempDir()
	seedSchemaVersion1DatabaseWithRun(t, root, "run-pre-migration")

	store, err := sqlite.Open(context.Background(), sqlite.WithRoot(root))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = store.Close() }()

	if count := schemaMigrationsCount(t, root); count != 3 {
		t.Errorf("schema_migrations count = %d, want 3", count)
	}
	assertMigration0003(t, root)

	var got core.Run
	err = store.WithTx(context.Background(), func(tx core.StoreTx) error {
		var err error
		got, err = tx.GetRun(context.Background(), "run-pre-migration")
		return err
	})
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	if got.SandboxLevel != 0 {
		t.Errorf("SandboxLevel for pre-migration run = %d, want 0", got.SandboxLevel)
	}
}

// seedSchemaVersion1DatabaseWithRun creates root's database file with
// only migration 0001 applied (schema_migrations recording version 1),
// and one run row already in it -- the starting condition
// TestOpen_AppliesMigration0002 upgrades from.
func seedSchemaVersion1DatabaseWithRun(t *testing.T, root, runID string) {
	t.Helper()
	db := rawDB(t, root)

	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS schema_migrations (
		version    INTEGER PRIMARY KEY,
		applied_at TEXT NOT NULL
	)`); err != nil {
		t.Fatalf("bootstrap schema_migrations: %v", err)
	}

	migration0001, err := os.ReadFile(filepath.Join("migrations", "0001_init.sql"))
	if err != nil {
		t.Fatalf("read 0001_init.sql: %v", err)
	}
	if _, err := db.Exec(string(migration0001)); err != nil {
		t.Fatalf("apply 0001_init.sql: %v", err)
	}
	if _, err := db.Exec("INSERT INTO schema_migrations (version, applied_at) VALUES (1, ?)", time.Now().UTC().Format(time.RFC3339)); err != nil {
		t.Fatalf("record migration 1: %v", err)
	}

	if _, err := db.Exec(
		"INSERT INTO runs (id, factory, state, created_at, version) VALUES (?, ?, ?, ?, ?)",
		runID, "example-factory", "queued", time.Now().UTC().Format(time.RFC3339Nano), 1,
	); err != nil {
		t.Fatalf("insert pre-migration run: %v", err)
	}
}

// rawDB opens a direct, bare connection to root's database file for
// test-only assertions that have no place in the Store's public API.
func rawDB(t *testing.T, root string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(root, "onrise.db"))
	if err != nil {
		t.Fatalf("rawDB: open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func schemaMigrationsCount(t *testing.T, root string) int {
	t.Helper()
	db := rawDB(t, root)
	var count int
	if err := db.QueryRow("SELECT COUNT(*) FROM schema_migrations").Scan(&count); err != nil {
		t.Fatalf("count schema_migrations: %v", err)
	}
	return count
}

func assertMigration0003(t *testing.T, root string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join("migrations", "0003_sandbox_started_at.sql")); err != nil {
		t.Fatalf("migration 0003 file: %v", err)
	}
	db := rawDB(t, root)
	var version int
	if err := db.QueryRow("SELECT version FROM schema_migrations WHERE version = 3").Scan(&version); err != nil {
		t.Fatalf("migration 0003 was not applied: %v", err)
	}
	if _, err := db.Exec("SELECT sandbox_started_at FROM attempts LIMIT 0"); err != nil {
		t.Fatalf("migration 0003 column missing: %v", err)
	}
}

func sqliteMasterSchema(t *testing.T, root string) string {
	t.Helper()
	db := rawDB(t, root)
	rows, err := db.Query("SELECT sql FROM sqlite_master ORDER BY name")
	if err != nil {
		t.Fatalf("query sqlite_master: %v", err)
	}
	defer func() { _ = rows.Close() }()

	var out string
	for rows.Next() {
		var s sql.NullString
		if err := rows.Scan(&s); err != nil {
			t.Fatalf("scan sqlite_master: %v", err)
		}
		out += s.String + ";"
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	return out
}

func insertFutureMigrationRow(t *testing.T, root string) {
	t.Helper()
	db := rawDB(t, root)
	if _, err := db.Exec("INSERT INTO schema_migrations (version, applied_at) VALUES (99, ?)", time.Now().UTC().Format(time.RFC3339)); err != nil {
		t.Fatalf("insert future migration row: %v", err)
	}
}
