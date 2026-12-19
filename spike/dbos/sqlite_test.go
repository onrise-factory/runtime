package dbos

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	tdbos "github.com/dbos-inc/dbos-transact-golang/dbos"
)

// atomicityInput/atomicityResult are the checkpointed input/output of
// atomicityWorkflow -- see TestAtomicity_AppRowAndStepCheckpoint.
type atomicityInput struct {
	AttemptID string
}

type atomicityResult struct {
	OK bool
}

var atomicityAppDBs sync.Map // map[string]*sql.DB

// errSimulatedKill stands in for a real SIGKILL landing between the app
// table's own commit and DBOS's own step-result commit: the step function
// returns this instead of a successful value, right after its own commit
// has already landed (design.md's "SQLite atomicity test" section).
var errSimulatedKill = errors.New("dbos atomicity test: simulated kill between the app commit and DBOS's own step checkpoint")

// atomicityWorkflow is this test's one registered workflow: a single step
// that writes a row to app_marker on a second, independent *sql.DB handle
// -- open on the same SQLite file DBOS's own SQLiteSystemDB handle uses --
// commits that write, then simulates a kill before returning successfully
// (so DBOS never records a successful step checkpoint for it).
func atomicityWorkflow(ctx tdbos.Context, input atomicityInput) (atomicityResult, error) {
	v, ok := atomicityAppDBs.Load(input.AttemptID)
	if !ok {
		return atomicityResult{}, fmt.Errorf("no app db registered for attempt %s", input.AttemptID)
	}
	appDB := v.(*sql.DB) //nolint:forcetypeassert // atomicityAppDBs only ever stores *sql.DB, via atomicityAppDBs.Store below

	_, err := tdbos.RunAsStep(ctx, func(context.Context) (string, error) {
		tx, err := appDB.Begin()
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
		// independent *sql.DB handle/transaction. Simulate a kill right
		// here, before this step function would otherwise return
		// successfully and let DBOS commit its own checkpoint.
		return "", errSimulatedKill
	})
	if err != nil {
		return atomicityResult{}, err
	}
	return atomicityResult{OK: true}, nil
}

// TestAtomicity_AppRowAndStepCheckpoint is AC6: write an application-table
// row and a DBOS step result in the same SQLite file within one attempt,
// and record whether they commit atomically. Per Assumption 6, the test
// uses two independent *sql.DB handles on the one file (one via
// SQLiteSystemDB, one a plain database/sql.Open) rather than a single
// shared handle -- the more conservative, production-realistic scenario
// that actually exercises SQLite's own file-level locking/WAL behavior.
func TestAtomicity_AppRowAndStepCheckpoint(t *testing.T) {
	home := t.TempDir()
	sysPath := filepath.Join(home, "dbos.sqlite")

	sysDB, err := sql.Open("sqlite", sysPath)
	if err != nil {
		t.Fatalf("opening system db handle: %v", err)
	}
	t.Cleanup(func() { _ = sysDB.Close() })

	appDB, err := sql.Open("sqlite", sysPath)
	if err != nil {
		t.Fatalf("opening app db handle: %v", err)
	}
	t.Cleanup(func() { _ = appDB.Close() })

	if _, err := appDB.Exec("CREATE TABLE app_marker(attempt TEXT PRIMARY KEY)"); err != nil {
		t.Fatalf("creating app_marker: %v", err)
	}

	attemptID := "attempt-atomicity-1"
	atomicityAppDBs.Store(attemptID, appDB)
	t.Cleanup(func() { atomicityAppDBs.Delete(attemptID) })

	ctx, err := tdbos.NewContext(context.Background(), tdbos.Config{
		AppName:            appName,
		SQLiteSystemDB:     sysDB,
		ApplicationVersion: pinnedApplicationVersion,
	})
	if err != nil {
		t.Fatalf("dbos.NewContext: %v", err)
	}
	tdbos.RegisterWorkflow(ctx, atomicityWorkflow)
	if err := ctx.Launch(); err != nil {
		t.Fatalf("Launch: %v", err)
	}
	t.Cleanup(func() { _ = tdbos.Shutdown(ctx, 10*time.Second) })

	handle, err := tdbos.RunWorkflow(ctx, atomicityWorkflow, atomicityInput{AttemptID: attemptID}, tdbos.WithWorkflowID(attemptID))
	if err != nil {
		t.Fatalf("RunWorkflow: %v", err)
	}
	_, resultErr := handle.GetResult()
	if resultErr == nil {
		t.Fatal("GetResult returned no error, want the simulated-kill error to have propagated as the workflow's own outcome")
	}

	// Reopen the question each side answers independently of the other,
	// exactly as a fresh process reconnecting to this file later would:
	// did the app row survive, and did DBOS record this attempt as
	// anything other than a failure?
	var appRowCount int
	if err := appDB.QueryRow("SELECT COUNT(*) FROM app_marker WHERE attempt = ?", attemptID).Scan(&appRowCount); err != nil {
		t.Fatalf("querying app_marker: %v", err)
	}
	appRowLanded := appRowCount == 1

	status, statusErr := handle.GetStatus()
	if statusErr != nil {
		t.Fatalf("GetStatus: %v", statusErr)
	}
	dbosRecordedSuccess := status.Status == tdbos.WorkflowStatusSuccess

	t.Logf("AC6 outcome: app row landed=%v, DBOS recorded success=%v, workflow status=%s", appRowLanded, dbosRecordedSuccess, status.Status)

	if !appRowLanded {
		t.Fatal("app_marker row did not survive its own commit -- unexpected, since that commit happened on an independent handle before the simulated kill")
	}
	if dbosRecordedSuccess {
		t.Fatal("DBOS recorded this workflow as successful, but the step function returned an error -- the simulated kill did not take effect")
	}

	// The observed answer (expected, per design.md: not atomic): the app
	// table's commit survived even though DBOS's own workflow outcome did
	// not succeed -- two independent commits on one SQLite file can land
	// or fail independently of each other, even though they share a file.
}
