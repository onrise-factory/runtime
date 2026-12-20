package engine

import (
	"database/sql"
	"fmt"
	"time"
)

// openSQLiteSystemDB opens dbPath the same way
// dbos-transact-golang@v1.11.0's own OpenSQLitePool does for a DSN it
// manages itself: WAL journaling, a 5s busy_timeout, foreign keys on,
// NORMAL synchronous, and immediate write-lock acquisition, all as DSN
// params so every connection in the pool inherits them. None of this
// happens when the caller supplies its own *sql.DB via
// Config.SQLiteSystemDB, so every *sql.DB this package opens against
// onrise.db applies it itself (ported from spike/dbos/engine.go's
// openSQLiteSystemDB, which found this necessary to avoid SQLITE_BUSY
// contention between DBOS's own writes and a concurrent reader).
func openSQLiteSystemDB(dbPath string) (*sql.DB, error) {
	dsn := dbPath + "?_txlock=immediate&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("engine: opening %s: %w", dbPath, err)
	}

	// journal_mode=WAL is database-wide, not per-connection, and switching
	// to it needs a lock a concurrent opener (the Store, or another
	// *sql.DB this package itself opens) could briefly hold.
	const maxAttempts = 20
	var execErr error
	for i := 0; i < maxAttempts; i++ {
		if _, execErr = db.Exec("PRAGMA journal_mode = WAL"); execErr == nil {
			return db, nil
		}
		time.Sleep(10 * time.Millisecond)
	}
	_ = db.Close()
	return nil, fmt.Errorf("engine: setting journal_mode=WAL on %s: %w", dbPath, execErr)
}
