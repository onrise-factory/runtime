package dbos

import (
	"context"
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	tdbos "github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/onrise-factory/runtime/spike/harness"
)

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

// runAtomicityCommitCase runs AtomicityWorkflow in-process, to completion,
// with no afterCommit hook: the control case, both writes expected to
// land normally.
func runAtomicityCommitCase(t *testing.T, ctx tdbos.Context, appDB *sql.DB, attemptID string) atomicityObservation {
	t.Helper()

	RegisterAtomicityAttempt(attemptID, appDB, nil)
	t.Cleanup(func() { UnregisterAtomicityAttempt(attemptID) })

	handle, err := tdbos.RunWorkflow(ctx, AtomicityWorkflow, AtomicityInput{AttemptID: attemptID}, tdbos.WithWorkflowID(attemptID))
	if err != nil {
		t.Fatalf("RunWorkflow (attempt %s): %v", attemptID, err)
	}
	_, workflowErr := handle.GetResult()

	obs := atomicityObservation{workflowErr: workflowErr}
	obs.appRowLanded = appRowLanded(t, appDB, attemptID)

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

// runAtomicityInterruptedCase is AC6's "interrupted" case (review finding:
// a real interruption, not an injected error DBOS itself records cleanly).
// It runs AtomicityWorkflow's one step in a separate OS process
// (spike/dbos/cmd/atomicitychild) and SIGKILLs that process the instant
// it signals (via markerPath) that the application row's own commit has
// landed -- strictly before the step function could ever return and let
// DBOS commit its own step checkpoint, which this never reaches.
func runAtomicityInterruptedCase(t *testing.T, home, sysPath, attemptID string) atomicityObservation {
	t.Helper()

	bin, err := harness.BuildBinary("github.com/onrise-factory/runtime/spike/dbos/cmd/atomicitychild", t.TempDir())
	if err != nil {
		t.Fatalf("building atomicitychild: %v", err)
	}

	markerPath := filepath.Join(t.TempDir(), "committed.marker")
	cmd := exec.Command(bin, "-db="+sysPath, "-attempt="+attemptID, "-marker="+markerPath) //nolint:gosec // bin, sysPath, attemptID and markerPath are all test-controlled values, never external input
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting atomicitychild: %v", err)
	}

	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(markerPath); err == nil {
			break
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			t.Fatalf("atomicitychild never wrote %s within the deadline: the app row's own commit never signaled", markerPath)
		}
		time.Sleep(5 * time.Millisecond)
	}

	// The marker exists: the app row's own commit has landed and
	// atomicitychild is now blocked in select{}, strictly before its step
	// function could return. Kill it right there.
	if err := cmd.Process.Kill(); err != nil {
		t.Fatalf("killing atomicitychild: %v", err)
	}
	_ = cmd.Wait() // expected to report the kill signal; not itself an assertion

	appDB, err := sql.Open("sqlite", sysPath)
	if err != nil {
		t.Fatalf("opening app db handle to read back the interrupted attempt: %v", err)
	}
	defer func() { _ = appDB.Close() }()

	obs := atomicityObservation{}
	obs.appRowLanded = appRowLanded(t, appDB, attemptID)

	client, cleanup, err := newClient(home)
	if err != nil {
		t.Fatalf("newClient (reading back the interrupted attempt): %v", err)
	}
	defer cleanup()
	steps, err := tdbos.GetWorkflowSteps(client, attemptID, tdbos.WithStepsLoadOutput(true))
	if err != nil {
		t.Fatalf("GetWorkflowSteps (interrupted attempt %s): %v", attemptID, err)
	}
	if len(steps) > 0 {
		obs.stepFound = true
		obs.step = steps[0]
	}
	return obs
}

func appRowLanded(t *testing.T, appDB *sql.DB, attemptID string) bool {
	t.Helper()
	var count int
	if err := appDB.QueryRow("SELECT COUNT(*) FROM app_marker WHERE attempt = ?", attemptID).Scan(&count); err != nil {
		t.Fatalf("querying app_marker (attempt %s): %v", attemptID, err)
	}
	return count == 1
}

// TestAtomicity_AppRowAndStepCheckpoint is AC6: write an application-table
// row and a DBOS step result in the same SQLite file within one attempt,
// and record whether they commit atomically. Per Assumption 6, the test
// uses two independent *sql.DB handles on the one file (one via
// SQLiteSystemDB, one a plain database/sql.Open) rather than a single
// shared handle -- the more conservative, production-realistic scenario
// that actually exercises SQLite's own file-level locking/WAL behavior.
//
// Review finding (round 2): the interrupted case must be a real
// interruption -- a SIGKILL landing strictly between the app commit and
// DBOS's own step-checkpoint commit -- not an injected error DBOS itself
// records cleanly as a normal step failure (which proves nothing was
// actually interrupted). runAtomicityInterruptedCase runs the step in a
// separate process (spike/dbos/cmd/atomicitychild) for exactly that
// reason. Both cases observe DBOS's own step record via GetWorkflowSteps
// directly, never inferring it from the workflow's overall terminal
// status.
//
// Review finding (round 3): the interrupted case must assert the pairing
// the PR reports (not atomic: the app row lands, but DBOS never records a
// successful step for that attempt), read from DBOS's own checkpoint via
// GetWorkflowSteps, not merely log it -- otherwise the test would still
// pass if DBOS recorded a successful step, contradicting the PR's finding.
func TestAtomicity_AppRowAndStepCheckpoint(t *testing.T) {
	home := t.TempDir()
	sysPath := filepath.Join(home, "dbos.sqlite")

	sysDB, err := openSQLiteSystemDB(sysPath)
	if err != nil {
		t.Fatalf("opening system db handle: %v", err)
	}
	t.Cleanup(func() { _ = sysDB.Close() })

	appDB, err := openSQLiteSystemDB(sysPath)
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
	tdbos.RegisterWorkflow(ctx, AtomicityWorkflow)
	if err := ctx.Launch(); err != nil {
		t.Fatalf("Launch: %v", err)
	}
	t.Cleanup(func() { _ = tdbos.Shutdown(ctx, 10*time.Second) })

	// Commit case: the step returns successfully. This is the control --
	// both writes should land, and DBOS should record a step with no
	// error. Asserted as a concrete expectation since it is the baseline
	// the interrupted case is measured against, not the atomicity
	// question itself.
	commit := runAtomicityCommitCase(t, ctx, appDB, "attempt-atomicity-commit")
	t.Logf("commit case: appRowLanded=%v stepFound=%v stepOutput=%v stepError=%v workflowErr=%v",
		commit.appRowLanded, commit.stepFound, commit.step.Output, commit.step.Error, commit.workflowErr)
	if commit.workflowErr != nil {
		t.Fatalf("commit case: workflow returned an error, want success: %v", commit.workflowErr)
	}
	if !commit.appRowLanded {
		t.Fatal("commit case: app_marker row did not land, want it to (no kill)")
	}
	if !commit.stepFound {
		t.Fatal("commit case: no step record found via GetWorkflowSteps, want one recording the successful output")
	}
	if commit.step.Error != nil {
		t.Fatalf("commit case: step recorded an error (%v), want none", commit.step.Error)
	}
	if err := tdbos.Shutdown(ctx, 10*time.Second); err != nil {
		t.Fatalf("shutting down commit-case DBOS context: %v", err)
	}

	// Interrupted case: a real SIGKILL, in a separate process, strictly
	// between the app row's own commit and DBOS's own step-checkpoint
	// commit (runAtomicityInterruptedCase's own doc). This asserts the
	// pairing AC6's answer rests on, read from DBOS's own checkpoint via
	// GetWorkflowSteps: the app row survives, but DBOS never records a
	// successful step for this attempt -- i.e. the two writes are not
	// atomic. If DBOS's own recovery ever changed to recheckpoint a
	// successful step here, this assertion is what would catch it.
	interrupted := runAtomicityInterruptedCase(t, home, sysPath, "attempt-atomicity-interrupted")
	t.Logf("interrupted case: appRowLanded=%v stepFound=%v stepOutput=%v stepError=%v",
		interrupted.appRowLanded, interrupted.stepFound, interrupted.step.Output, interrupted.step.Error)
	if !interrupted.appRowLanded {
		t.Fatal("interrupted case: app_marker row did not survive its own commit -- unexpected, since that commit happened on an independent handle, and the process was killed only after confirming it")
	}
	if interrupted.stepFound && interrupted.step.Error == nil {
		t.Fatalf("interrupted case: DBOS recorded a successful step (output=%v, error=%v) for an attempt killed before its step checkpoint could commit -- this contradicts the PR's 'not atomic; no step' finding: either DBOS's checkpointing behaviour changed, or the kill no longer lands where this test intends",
			interrupted.step.Output, interrupted.step.Error)
	}

	// The observed answer (AC6, asserted above): the app row commits on
	// its own independent handle, but DBOS never records a successful
	// step checkpoint for the killed attempt -- the two writes are not
	// atomic (design.md's expectation, confirmed here against DBOS's real
	// checkpoint read rather than a predetermined guess).
}
