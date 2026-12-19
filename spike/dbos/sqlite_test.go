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
	AttemptID    string
	SimulateKill bool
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
// commits that write, then either returns successfully (the commit case)
// or simulates a kill by returning an error instead (the interrupted
// case), per input.SimulateKill. Both cases share this one function so
// the only difference between the two recorded outcomes is that one
// thing, not two different code paths.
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
		// independent *sql.DB handle/transaction. In the interrupted
		// case, simulate a kill right here, before this step function
		// would otherwise return successfully and let DBOS commit its
		// own step checkpoint.
		if input.SimulateKill {
			return "", errSimulatedKill
		}
		return "app-row-committed", nil
	})
	if err != nil {
		return atomicityResult{}, err
	}
	return atomicityResult{OK: true}, nil
}

// atomicityObservation is everything TestAtomicity_AppRowAndStepCheckpoint
// reads back independently for one attempt: whether the app table's own
// row survived, and DBOS's own recorded step/operation-output for that
// attempt's one step (found at all, and its Output/Error), read via
// GetWorkflowSteps rather than inferred from the workflow's overall
// terminal status.
type atomicityObservation struct {
	appRowLanded bool
	stepFound    bool
	step         tdbos.StepInfo
	workflowErr  error
}

func runAtomicityCase(t *testing.T, ctx tdbos.Context, appDB *sql.DB, attemptID string, simulateKill bool) atomicityObservation {
	t.Helper()

	atomicityAppDBs.Store(attemptID, appDB)
	t.Cleanup(func() { atomicityAppDBs.Delete(attemptID) })

	handle, err := tdbos.RunWorkflow(ctx, atomicityWorkflow, atomicityInput{AttemptID: attemptID, SimulateKill: simulateKill}, tdbos.WithWorkflowID(attemptID))
	if err != nil {
		t.Fatalf("RunWorkflow (attempt %s): %v", attemptID, err)
	}
	_, workflowErr := handle.GetResult()

	var obs atomicityObservation
	obs.workflowErr = workflowErr

	// Reopen the question each side answers independently of the other,
	// exactly as a fresh process reconnecting to this file later would:
	// did the app row survive?
	var appRowCount int
	if err := appDB.QueryRow("SELECT COUNT(*) FROM app_marker WHERE attempt = ?", attemptID).Scan(&appRowCount); err != nil {
		t.Fatalf("querying app_marker (attempt %s): %v", attemptID, err)
	}
	obs.appRowLanded = appRowCount == 1

	// Read DBOS's own recorded step/operation-output directly, instead
	// of inferring it from the workflow's overall terminal status
	// (review finding): GetWorkflowSteps is what actually answers "what
	// did DBOS itself record for this one step", whether or not the
	// workflow as a whole ended in SUCCESS or ERROR.
	steps, err := tdbos.GetWorkflowSteps(ctx, attemptID, tdbos.WithStepsLoadOutput(true))
	if err != nil {
		t.Fatalf("GetWorkflowSteps (attempt %s): %v", attemptID, err)
	}
	if len(steps) > 0 {
		obs.stepFound = true
		obs.step = steps[0]
	}
	return obs
}

// TestAtomicity_AppRowAndStepCheckpoint is AC6: write an application-table
// row and a DBOS step result in the same SQLite file within one attempt,
// and record whether they commit atomically. Per Assumption 6, the test
// uses two independent *sql.DB handles on the one file (one via
// SQLiteSystemDB, one a plain database/sql.Open) rather than a single
// shared handle -- the more conservative, production-realistic scenario
// that actually exercises SQLite's own file-level locking/WAL behavior.
//
// Review finding: this must observe both writes directly under a commit
// case and an interrupted case, not infer the step's own outcome from the
// workflow's overall terminal status alone (which only shows SUCCESS or
// ERROR for the whole workflow, not what got checkpointed for the one
// step in question). Both cases run against the same SQLite file and the
// same registered workflow, differing only in SimulateKill.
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

	// Commit case: the step returns successfully. This is the control --
	// both writes should land, and DBOS should record a step with no
	// error. Asserted as a concrete expectation since it is the baseline
	// the interrupted case is measured against, not the atomicity
	// question itself.
	commit := runAtomicityCase(t, ctx, appDB, "attempt-atomicity-commit", false)
	t.Logf("commit case: appRowLanded=%v stepFound=%v stepOutput=%v stepError=%v workflowErr=%v",
		commit.appRowLanded, commit.stepFound, commit.step.Output, commit.step.Error, commit.workflowErr)
	if commit.workflowErr != nil {
		t.Fatalf("commit case: workflow returned an error, want success: %v", commit.workflowErr)
	}
	if !commit.appRowLanded {
		t.Fatal("commit case: app_marker row did not land, want it to (no kill simulated)")
	}
	if !commit.stepFound {
		t.Fatal("commit case: no step record found via GetWorkflowSteps, want one recording the successful output")
	}
	if commit.step.Error != nil {
		t.Fatalf("commit case: step recorded an error (%v), want none", commit.step.Error)
	}

	// Interrupted case: the step returns the simulated-kill error right
	// after its own commit lands. What DBOS recorded for this one step
	// is reported, not asserted to be any particular value -- that
	// recorded state (found or not, with or without an error) is itself
	// the observed answer to AC6's atomicity question.
	interrupted := runAtomicityCase(t, ctx, appDB, "attempt-atomicity-interrupted", true)
	t.Logf("interrupted case: appRowLanded=%v stepFound=%v stepOutput=%v stepError=%v workflowErr=%v",
		interrupted.appRowLanded, interrupted.stepFound, interrupted.step.Output, interrupted.step.Error, interrupted.workflowErr)
	if interrupted.workflowErr == nil {
		t.Fatal("interrupted case: workflow returned no error, want the simulated-kill error to have propagated as the workflow's own outcome")
	}
	if !interrupted.appRowLanded {
		t.Fatal("interrupted case: app_marker row did not survive its own commit -- unexpected, since that commit happened on an independent handle before the simulated kill, regardless of what DBOS itself recorded afterward")
	}

	// The observed answer (AC6): the app table's own commit survives
	// independently of whatever DBOS recorded for the step in the same
	// file -- see the two t.Logf lines above for exactly what each side
	// shows, since that recorded detail is what answers "atomic or not"
	// (design.md's expectation: not atomic), not a predetermined check.
}
