package dbos

import (
	"context"
	"database/sql"
	"fmt"
	"sync"

	tdbos "github.com/dbos-inc/dbos-transact-golang/dbos"
)

// AtomicityInput/AtomicityResult are the checkpointed input/output of
// AtomicityWorkflow. Exported, along with AtomicityWorkflow and
// RegisterAtomicityAttempt/UnregisterAtomicityAttempt, so
// spike/dbos/cmd/atomicitychild -- a separate OS process, needed for
// TestAtomicity_AppRowAndStepCheckpoint's "interrupted" case (sqlite_test.go)
// to run under a real SIGKILL rather than an injected error -- can drive
// the exact same workflow sqlite_test.go's own "commit" case runs
// in-process.
type AtomicityInput struct {
	AttemptID string
}

type AtomicityResult struct {
	OK bool
}

var atomicityAttempts sync.Map // map[string]atomicityAttemptContext

type atomicityAttemptContext struct {
	appDB *sql.DB
	// afterCommit, if set, runs after the application row's own commit
	// lands and before the step returns -- the one place a caller can
	// inject a real interruption (e.g. signal an external process then
	// block forever, so a SIGKILL lands strictly between the app commit
	// and whatever DBOS's own step-checkpoint commit would otherwise do
	// once the step function returned, which this process would then
	// never reach). nil means "return immediately": the ordinary,
	// uninterrupted path.
	afterCommit func() error
}

// RegisterAtomicityAttempt registers attemptID's app db handle, and an
// optional afterCommit hook, for AtomicityWorkflow to use once it runs.
func RegisterAtomicityAttempt(attemptID string, appDB *sql.DB, afterCommit func() error) {
	atomicityAttempts.Store(attemptID, atomicityAttemptContext{appDB: appDB, afterCommit: afterCommit})
}

// UnregisterAtomicityAttempt removes attemptID's registration.
func UnregisterAtomicityAttempt(attemptID string) {
	atomicityAttempts.Delete(attemptID)
}

// AtomicityWorkflow is TestAtomicity_AppRowAndStepCheckpoint's one
// registered workflow: a single step that writes a row to app_marker on
// a second, independent *sql.DB handle -- open on the same SQLite file
// DBOS's own SQLiteSystemDB handle uses -- commits that write, then
// calls the attempt's registered afterCommit hook, if any, before
// returning.
func AtomicityWorkflow(ctx tdbos.Context, input AtomicityInput) (AtomicityResult, error) {
	v, ok := atomicityAttempts.Load(input.AttemptID)
	if !ok {
		return AtomicityResult{}, fmt.Errorf("dbos: no registered atomicity attempt for %s", input.AttemptID)
	}
	ac := v.(atomicityAttemptContext) //nolint:forcetypeassert // atomicityAttempts only ever stores atomicityAttemptContext, via RegisterAtomicityAttempt

	_, err := tdbos.RunAsStep(ctx, func(context.Context) (string, error) {
		tx, err := ac.appDB.Begin()
		if err != nil {
			return "", err
		}
		if _, err := tx.Exec("INSERT INTO app_marker(attempt) VALUES (?)", input.AttemptID); err != nil {
			_ = tx.Rollback()
			return "", err
		}
		if err := tx.Commit(); err != nil {
			return "", err
		}
		// The app table's own commit has now landed, on its own
		// independent *sql.DB handle/transaction.
		if ac.afterCommit != nil {
			if err := ac.afterCommit(); err != nil {
				return "", err
			}
		}
		return "app-row-committed", nil
	})
	if err != nil {
		return AtomicityResult{}, err
	}
	return AtomicityResult{OK: true}, nil
}
