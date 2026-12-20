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
