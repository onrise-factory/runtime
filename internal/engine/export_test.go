package engine

import (
	"context"

	"github.com/onrise-factory/runtime/internal/core"
)

// RecordIntentOnlyAttemptForTest records exactly the bookkeeping row Start
// would have written before ever calling RunWorkflow, so
// TestRecover_IntentWithoutWorkflow_Resumes can simulate a crash in the
// gap between the two without reaching into this package's unexported
// fields from outside it.
func RecordIntentOnlyAttemptForTest(e *Engine, runID string, attempt core.Attempt) error {
	return e.saveAttemptRow(context.Background(), attemptRow{
		AttemptID:  string(attempt.ID),
		RunID:      runID,
		Gate:       "",
		BaseCommit: attempt.BaseCommit,
		WorkDir:    e.workDir(runID),
	})
}

// RunIDForAttemptForTest returns the run ID this package's own
// bookkeeping recorded for attemptID. The harness shim's Approve
// (harness.Engine's signature, not this package's own) is given only an
// attempt ID, never a run ID, so it needs this to call this package's
// own Send, which requires one.
func RunIDForAttemptForTest(ctx context.Context, e *Engine, attemptID string) (string, error) {
	row, err := e.loadAttemptRow(ctx, attemptID)
	if err != nil {
		return "", err
	}
	return row.RunID, nil
}

// ReserveDecisionForTest calls this package's own reserveDecision
// directly, letting a test simulate the crash gap between Send's
// atomic reservation commit and its later DBOS delivery (fix round 4,
// issue 3), without ever calling Send itself.
func ReserveDecisionForTest(ctx context.Context, e *Engine, attemptID, approver string, approved bool) (bool, error) {
	return e.reserveDecision(ctx, attemptID, approver, approved)
}
