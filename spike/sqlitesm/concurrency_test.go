package sqlitesm

import (
	"database/sql"
	"sync"
	"testing"
)

// TestConcurrentUpdates_SameRow_NoLostOrTornUpdate is AC4's test: two
// goroutines racing a conflicting UPDATE against the same attempts row
// through withImmediateTx must both return without error, and the row's
// final status must be exactly one of the two values they raced to set
// -- never a torn or lost update, and never SQLITE_BUSY (busy_timeout
// plus _txlock=immediate serialize the two writers at the SQLite level:
// the second BEGIN IMMEDIATE blocks until the first commits). Run with
// go test -race so the Go race detector additionally confirms there is
// no unsynchronized access to any in-process state the two goroutines
// share beyond the one *sql.DB, which database/sql itself makes
// concurrency-safe.
func TestConcurrentUpdates_SameRow_NoLostOrTornUpdate(t *testing.T) {
	db, err := openDB(t.TempDir())
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	defer func() { _ = db.Close() }()

	const attemptID = "attempt-race"
	if err := withImmediateTx(db, func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO attempts(run_id, step, attempt_id, base_commit, status) VALUES (?, ?, ?, ?, 'running')`,
			"run-race", "K0", attemptID, "base")
		return err
	}); err != nil {
		t.Fatalf("seeding attempts row: %v", err)
	}

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	setStatus := func(s string) {
		defer wg.Done()
		errs <- withImmediateTx(db, func(tx *sql.Tx) error {
			_, err := tx.Exec(`UPDATE attempts SET status = ? WHERE attempt_id = ?`, s, attemptID)
			return err
		})
	}

	wg.Add(2)
	go setStatus("succeeded")
	go setStatus("failed")
	wg.Wait()
	close(errs)

	for err := range errs {
		if err != nil {
			t.Errorf("concurrent UPDATE returned error: %v", err)
		}
	}

	var finalStatus string
	if err := db.QueryRow(`SELECT status FROM attempts WHERE attempt_id = ?`, attemptID).Scan(&finalStatus); err != nil {
		t.Fatalf("querying final status: %v", err)
	}
	if finalStatus != "succeeded" && finalStatus != "failed" {
		t.Errorf("final status = %q, want %q or %q (a torn or lost update)", finalStatus, "succeeded", "failed")
	}
}
