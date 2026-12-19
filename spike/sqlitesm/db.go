package sqlitesm

import (
	"database/sql"
	"fmt"
	"path/filepath"

	_ "modernc.org/sqlite"
)

// dbFileName is the engine's own SQLite file, created fresh under each
// iteration's Env.Home (Assumption 4: no handle is ever held across a kill
// point, since each Start/Resume/Approve/Cancel call is a separate OS
// process in the real harness run).
const dbFileName = "sqlitesm.db"

// schema creates the two tables doc.go documents, scoped to D2's "narrow"
// constraint: no DAG, retry-policy or scheduling table. status moves
// running -> waiting_approval -> approved -> completed; completed is set
// only once the post-approval step has actually run (finalize_ran=1),
// whether that step did real work (the build-tagged fixtures) or nothing
// at all (the default build's no-op) -- so "completed" plus
// finalize_ran=1 is always a recorded, observed outcome, never confused
// with "the post-approval step has not run yet" (finalize_ran=0).
const schema = `
CREATE TABLE IF NOT EXISTS attempts (
	run_id        TEXT NOT NULL,
	step          TEXT NOT NULL,
	attempt_id    TEXT NOT NULL,
	base_commit   TEXT NOT NULL,
	result_commit TEXT NOT NULL DEFAULT '',
	posted        INTEGER NOT NULL DEFAULT 0,
	status        TEXT NOT NULL DEFAULT 'running',
	finalize_ran  INTEGER NOT NULL DEFAULT 0,
	finalized_by  TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (run_id, step, attempt_id)
);

CREATE TABLE IF NOT EXISTS approvals (
	gate       TEXT NOT NULL,
	attempt_id TEXT NOT NULL,
	approver   TEXT NOT NULL,
	approved   INTEGER NOT NULL,
	PRIMARY KEY (gate, attempt_id, approver)
);
`

// dsn builds the one DSN every openDB call against home uses: WAL journal
// mode and a 5000ms busy_timeout configured on connection open, and
// _txlock=immediate so a plain db.Begin() already starts with BEGIN
// IMMEDIATE (AC3), without hand-writing that SQL at each write call site.
func dsn(home string) string {
	return fmt.Sprintf("file:%s?_journal_mode=WAL&_busy_timeout=5000&_txlock=immediate", filepath.Join(home, dbFileName))
}

// openDB opens (creating if necessary) the sqlitesm database under home,
// configured per dsn, and ensures schema exists.
func openDB(home string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", dsn(home))
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

// withImmediateTx runs fn inside one transaction opened with db.Begin() —
// BEGIN IMMEDIATE, per the DSN's _txlock=immediate — committing on success
// and rolling back on any error from fn. Every AC3 state change in
// engine.go calls this, so "a single transaction started with BEGIN
// IMMEDIATE" is visibly true at each write call site.
func withImmediateTx(db *sql.DB, fn func(tx *sql.Tx) error) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}
