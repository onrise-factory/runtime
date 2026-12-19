package sqlitesm

import "testing"

// TestOpenDB_PragmasConfigured is this slice's first failing test (plan.md
// Slice 1): openDB must configure WAL journal mode and a busy_timeout of
// at least 5000ms (AC3's pragma half).
func TestOpenDB_PragmasConfigured(t *testing.T) {
	db, err := openDB(t.TempDir())
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	defer func() { _ = db.Close() }()

	var journalMode string
	if err := db.QueryRow("PRAGMA journal_mode").Scan(&journalMode); err != nil {
		t.Fatalf("PRAGMA journal_mode: %v", err)
	}
	if journalMode != "wal" {
		t.Errorf("journal_mode = %q, want %q", journalMode, "wal")
	}

	var busyTimeout int
	if err := db.QueryRow("PRAGMA busy_timeout").Scan(&busyTimeout); err != nil {
		t.Fatalf("PRAGMA busy_timeout: %v", err)
	}
	if busyTimeout < 5000 {
		t.Errorf("busy_timeout = %d, want >= 5000", busyTimeout)
	}
}
