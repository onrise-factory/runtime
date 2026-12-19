package sqlitesm

import (
	"database/sql"
	"fmt"
	"sync"
	"testing"
)

// TestConcurrentUpdates_SameRow_NoLostOrTornUpdate is AC4's test: many
// goroutines racing read-modify-write increments against the same
// attempts row through withImmediateTx must together produce the exact
// expected final count -- a lost update (two increments both reading the
// same starting value) would under-count -- and must leave a second
// column, written in the same transaction as a value derived from the
// counter, coherent with the counter's final value -- a torn update
// (one column's write landing without the other's) would desync them.
// Run with go test -race so the Go race detector additionally confirms
// there is no unsynchronized access to any in-process state the
// goroutines share beyond the one *sql.DB, which database/sql itself
// makes concurrency-safe.
//
// This is a genuine read-modify-write race, not two goroutines each
// setting a fixed, independent value: either goroutine accepting the
// other's result (as a plain overwrite test does) is indistinguishable
// from a lost update, so that shape of test cannot prove AC4. A manual,
// uncommitted experiment (swapping dsn's _txlock=immediate for
// _txlock=deferred) confirmed this test actually depends on BEGIN
// IMMEDIATE's serialization: see the PR description for what that
// experiment found.
func TestConcurrentUpdates_SameRow_NoLostOrTornUpdate(t *testing.T) {
	db, err := openDB(t.TempDir())
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	defer func() { _ = db.Close() }()

	const attemptID = "attempt-race"
	if err := withImmediateTx(db, func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO attempts(run_id, step, attempt_id, base_commit, status, posted) VALUES (?, ?, ?, ?, 'running', 0)`,
			"run-race", "K0", attemptID, "base")
		return err
	}); err != nil {
		t.Fatalf("seeding attempts row: %v", err)
	}

	const goroutines = 8
	const incrementsPerGoroutine = 25
	const wantTotal = goroutines * incrementsPerGoroutine

	increment := func() error {
		return withImmediateTx(db, func(tx *sql.Tx) error {
			var cur int
			if err := tx.QueryRow(`SELECT posted FROM attempts WHERE attempt_id = ?`, attemptID).Scan(&cur); err != nil {
				return err
			}
			next := cur + 1
			_, err := tx.Exec(`UPDATE attempts SET posted = ?, base_commit = ? WHERE attempt_id = ?`,
				next, fmt.Sprintf("counter-%d", next), attemptID)
			return err
		})
	}

	var wg sync.WaitGroup
	errs := make(chan error, goroutines*incrementsPerGoroutine)
	wg.Add(goroutines)
	for range goroutines {
		go func() {
			defer wg.Done()
			for range incrementsPerGoroutine {
				errs <- increment()
			}
		}()
	}
	wg.Wait()
	close(errs)

	for err := range errs {
		if err != nil {
			t.Errorf("concurrent increment returned error: %v", err)
		}
	}

	var finalCount int
	var finalBaseCommit string
	if err := db.QueryRow(`SELECT posted, base_commit FROM attempts WHERE attempt_id = ?`, attemptID).
		Scan(&finalCount, &finalBaseCommit); err != nil {
		t.Fatalf("querying final row: %v", err)
	}

	if finalCount != wantTotal {
		t.Errorf("final posted = %d, want %d (a lost update: two increments read the same starting value)", finalCount, wantTotal)
	}
	wantBaseCommit := fmt.Sprintf("counter-%d", finalCount)
	if finalBaseCommit != wantBaseCommit {
		t.Errorf("final base_commit = %q, want %q (a torn update: posted and base_commit disagree about which increment wrote last)", finalBaseCommit, wantBaseCommit)
	}
}
