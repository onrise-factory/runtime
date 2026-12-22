package engine

import (
	"context"

	tdbos "github.com/dbos-inc/dbos-transact-golang/dbos"

	"github.com/onrise-factory/runtime/internal/core"
)

// SetLaunchAttemptHookForTest observes each caller at the launch boundary,
// before it enters the once gate. Configure it before concurrent calls.
func SetLaunchAttemptHookForTest(e *Engine, hook func()) {
	e.onLaunchAttempt = hook
}

// RecordIntentOnlyAttemptForTest records exactly the bookkeeping row Start
// would have written before ever calling RunWorkflow, so
// TestRecover_IntentWithoutWorkflow_Resumes can simulate a crash in the
// gap between the two without reaching into this package's unexported
// fields from outside it.
func RecordIntentOnlyAttemptForTest(e *Engine, runID string, attempt core.Attempt) error {
	_, err := e.saveAttemptRow(context.Background(), attemptRow{
		AttemptID:  string(attempt.ID),
		RunID:      runID,
		Gate:       "",
		BaseCommit: attempt.BaseCommit,
		WorkDir:    e.workDir(runID),
	})
	return err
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

// DecidedDecisionForTest returns the decision this package's own
// bookkeeping has durably reserved for attemptID (approver, approved,
// ok — ok is false if none has been reserved yet). The harness shim's
// Approve uses this to record the harness-neutral "counted approval"
// file from what the adapter actually persisted, never from its own
// input parameters (fix round 4, issue 4).
func DecidedDecisionForTest(ctx context.Context, e *Engine, attemptID string) (approver string, approved bool, ok bool, err error) {
	row, err := e.loadAttemptRow(ctx, attemptID)
	if err != nil {
		return "", false, false, err
	}
	return row.DecisionApprover, row.DecisionApproved, row.Decided, nil
}

// SetWorkDirForTest overrides the worktree directory Start/Recover
// compute for an attempt's one step, letting the harness shim point
// this package's own step execution at the harness's fixed
// per-iteration worktree (harness.Env.WorktreeDir) instead of this
// package's own default "<home>/worktrees/<runID>" path — so the
// shim's core.Executor can operate on exactly core.StepInput.WorkDir
// (fix round 4, issue 4), the same path the rest of the adapter
// resets and records against, rather than a second, harness-side path
// of its own that the adapter never even sees.
func SetWorkDirForTest(e *Engine, fn func(runID string) string) {
	e.workDirFunc = fn
}

// SetIntentRecordedHookForTest registers a hook Start calls the instant
// both of its own writes — the Store's attempt intent and this
// package's own attemptRow — are durably committed, before it does
// anything else (launching DBOS, running the step). The harness shim
// uses this to announce K1 at exactly that moment (fix round 4, issue
// 4), rather than before the adapter has recorded anything at all.
func SetIntentRecordedHookForTest(e *Engine, fn func(runID, attemptID string) error) {
	e.onIntentRecorded = fn
}

// BaseCommitForAttemptForTest returns the base commit this package's
// own bookkeeping recorded for attemptID -- the adapter's own durable
// record of what Start was actually given, read back after the fact.
// The harness shim uses this to write its own base-commit record from
// what the adapter persisted, never from the shim's own git-init
// return value (design.md "Orchestrator correction 3": adapter-owned
// evidence is read back from what the adapter persisted).
func BaseCommitForAttemptForTest(ctx context.Context, e *Engine, attemptID string) (string, error) {
	row, err := e.loadAttemptRow(ctx, attemptID)
	if err != nil {
		return "", err
	}
	return row.BaseCommit, nil
}

// BindManagedAttemptForTest calls this package's own bindManagedAttempt
// directly, so a test can exercise Factory #100 Gate 2's first approved
// slice -- an explicit managed marker and generation binding, persisted
// atomically with this attempt's own engine_attempts row -- without any
// production code path (Start, Recover) ever calling it, since none
// does yet.
func BindManagedAttemptForTest(ctx context.Context, e *Engine, runID string, attempt core.Attempt, generation uint64) error {
	return e.bindManagedAttempt(ctx, attemptRow{
		AttemptID:  string(attempt.ID),
		RunID:      runID,
		Gate:       "",
		BaseCommit: attempt.BaseCommit,
		WorkDir:    e.workDir(runID),
	}, generation)
}

// ManagedAttemptForTest returns the managed marker and generation this
// package's own bookkeeping holds for attemptID, read back the same way
// loadAttemptRow does for production code -- letting a test verify a
// managed binding without reaching into this package's unexported
// attemptRow fields itself.
func ManagedAttemptForTest(ctx context.Context, e *Engine, attemptID string) (managed bool, generation uint64, err error) {
	row, err := e.loadAttemptRow(ctx, attemptID)
	if err != nil {
		return false, 0, err
	}
	return row.Managed, row.Generation, nil
}

// AttemptWorkflowStatusForTest returns attemptID's current DBOS
// workflow status directly -- letting a test assert a managed
// attempt's replay actually left it WorkflowStatusSuspended
// (recoverable), never WorkflowStatusError (terminal), rather than
// inferring it only from Store-side or executor-call-count side
// effects that a different failure could coincidentally also produce.
func AttemptWorkflowStatusForTest(e *Engine, attemptID string) (tdbos.WorkflowStatusType, error) {
	handle, err := tdbos.RetrieveWorkflow[attemptResult](e.ctx, attemptID)
	if err != nil {
		return "", err
	}
	st, err := handle.GetStatus()
	if err != nil {
		return "", err
	}
	return st.Status, nil
}

// MarkManagedForTest force-sets attemptID's already-existing
// engine_attempts row to managed with generation, bypassing
// bindManagedAttempt's insert-only contract. It exists only to simulate
// a managed attempt whose DBOS workflow was already started under the
// legacy path before Factory #100 Gate 2's real activation (still
// in-progress, separate work) ever creates one that way -- the
// "restart/queued" replay scenario, as opposed to bindManagedAttempt's
// own "missing workflow" scenario.
func MarkManagedForTest(ctx context.Context, e *Engine, attemptID string, generation uint64) error {
	_, err := e.db.ExecContext(ctx, `UPDATE engine_attempts SET managed = 1, generation = ? WHERE attempt_id = ?`, generation, attemptID)
	return err
}

// CountApprovalNotificationsForTest counts the rows DBOS's own
// "notifications" table (in the same shared onrise.db file, AC7) holds
// for attemptID's approval topic — the ground truth for how many
// distinct messages Send actually delivered to DBOS, independent of
// this package's own engine_attempts bookkeeping (fix round 4 pass 2,
// issue 3).
func CountApprovalNotificationsForTest(ctx context.Context, e *Engine, attemptID string) (int, error) {
	var n int
	err := e.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM notifications WHERE destination_uuid = ? AND topic = ?`,
		attemptID, approvalTopic,
	).Scan(&n)
	return n, err
}
