package engine

import (
	"context"
	"database/sql"
	"sync"
	"time"

	tdbos "github.com/dbos-inc/dbos-transact-golang/dbos"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/ownership"
)

// ClosedForTest reports whether Close has actually released the backing
// *sql.DB and log file handles yet -- false after a Close that returned
// ErrShutdownIncomplete, since that path must leave them open.
func ClosedForTest(e *Engine) bool {
	e.closeMu.Lock()
	defer e.closeMu.Unlock()
	return e.closed
}

func ProbeBackingForTest(e *Engine) error {
	if err := e.db.Ping(); err != nil {
		return err
	}
	_, err := e.logFile.Stat()
	return err
}

// ForceAdmitManagedAttemptForTest exercises the workflow's admission gate
// without fabricating ownership evidence in tests of unrelated behavior.
func ForceAdmitManagedAttemptForTest(e *Engine, attemptID string, generation uint64) {
	e.admitted.Store(attemptID, generation)
}

// SetShutdownTimeoutForTest overrides the timeout Close's single call to
// the underlying DBOS Shutdown is bounded by, letting a test force the
// "work still pending" path (a blocked step outliving the timeout)
// without waiting out the real, multi-second default.
func SetShutdownTimeoutForTest(e *Engine, d time.Duration) {
	e.shutdownTimeout = d
}

// SetLaunchAttemptHookForTest observes each caller at the launch boundary,
// before it enters the once gate. Configure it before concurrent calls.
func SetLaunchAttemptHookForTest(e *Engine, hook func()) {
	e.onLaunchAttempt = hook
}

func SetWaitSignalHookForTest(e *Engine, hook func(string, bool)) {
	e.onWaitSignal = func(id string, signal waitSignal) { hook(id, signal.waitingApproval) }
}

func SetWaitSignalDoneHookForTest(e *Engine, hook func(string, bool)) {
	e.onWaitSignalDone = func(id string, signal waitSignal) { hook(id, signal.waitingApproval) }
}

func SetWaitRegisteredHookForTest(e *Engine, hook func(string)) {
	e.onWaitRegistered = hook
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

// BindManagedAttemptForTest calls bindManagedAttempt directly.
func BindManagedAttemptForTest(ctx context.Context, e *Engine, runID string, attempt core.Attempt, generation uint64) error {
	var existing string
	err := e.db.QueryRowContext(ctx, `SELECT run_id FROM attempts WHERE id = ?`, attempt.ID).Scan(&existing)
	if err == sql.ErrNoRows {
		if err := e.store.WithTx(ctx, func(tx core.StoreTx) error { return tx.RecordAttemptIntent(ctx, runID, attempt) }); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	return e.bindManagedAttempt(ctx, attemptRow{
		AttemptID:  string(attempt.ID),
		RunID:      runID,
		Gate:       "",
		BaseCommit: attempt.BaseCommit,
		WorkDir:    e.workDir(runID),
	}, generation)
}

// ManagedAttemptForTest returns the managed marker and generation for attemptID.
func ManagedAttemptForTest(ctx context.Context, e *Engine, attemptID string) (managed bool, generation uint64, err error) {
	row, err := e.loadAttemptRow(ctx, attemptID)
	if err != nil {
		return false, 0, err
	}
	return row.Managed, row.Generation, nil
}

// AttemptWorkflowStatusForTest returns attemptID's current DBOS workflow status directly.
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

// MarkManagedForTest force-sets attemptID's existing row to managed with generation.
func MarkManagedForTest(ctx context.Context, e *Engine, attemptID string, generation uint64) error {
	_, err := e.db.ExecContext(ctx, `UPDATE engine_attempts SET managed = 1, generation = ? WHERE attempt_id = ?`, generation, attemptID)
	return err
}

// OwnershipLaunchDirForTest returns the ownership launch directory
// Recover's own ownership-verified admission consults for attemptID, so a
// test can reserve/launch real evidence at exactly the path the production
// code reads back -- without this package exporting runAgentCheckName
// itself.
func OwnershipLaunchDirForTest(e *Engine, attemptID string) (string, error) {
	return ownership.LaunchDir(e.home, attemptID, runAgentCheckName)
}

// CountApprovalNotificationsForTest counts the rows DBOS's own
// "notifications" table (in the same shared onrise.db file, AC7) holds
// for attemptID's approval topic — the ground truth for how many
// distinct messages Send actually delivered to DBOS, independent of
// this package's own engine_attempts bookkeeping (fix round 4 pass 2,
// issue 3).
// DispatchTokenValueForTest extracts ctx's dispatch token as an opaque
// value, so a test can rebuild a context carrying a genuine token's
// value but detached from its dispatch's own cancellation chain.
func DispatchTokenValueForTest(ctx context.Context) any {
	return ctx.Value(dispatchTokenKey{})
}

// WithDetachedDispatchTokenForTest embeds token into base, which
// never itself cancels -- a caller presenting a stale/stolen token
// value without inheriting the real dispatch's cancellation.
func WithDetachedDispatchTokenForTest(base context.Context, token any) context.Context {
	return context.WithValue(base, dispatchTokenKey{}, token)
}

// DeleteStepExecutionEntryForTest removes attemptID's live stepExecs
// entry without cancelling its context -- simulating endStepExec's
// own cleanup, which only deletes the entry, never cancels.
func DeleteStepExecutionEntryForTest(e *Engine, attemptID string) {
	e.stepExecs.Delete(attemptID)
}

// CancelStepExecutionForTest cancels attemptID's live stepExecution
// context directly, without waiting for the step to unwind.
func CancelStepExecutionForTest(e *Engine, attemptID string) bool {
	v, ok := e.stepExecs.Load(attemptID)
	if !ok {
		return false
	}
	se, ok := v.(*stepExecution)
	if !ok {
		return false
	}
	se.cancel()
	return true
}

func CountApprovalNotificationsForTest(ctx context.Context, e *Engine, attemptID string) (int, error) {
	var n int
	err := e.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM notifications WHERE destination_uuid = ? AND topic = ?`,
		attemptID, approvalTopic,
	).Scan(&n)
	return n, err
}

// HasManagedClaimForTest reports whether this Engine holds attemptID's claim.
func HasManagedClaimForTest(e *Engine, attemptID string) bool {
	return e.hasClaim(attemptID)
}

// ClaimPendingManagedForTest races claimPendingManagedFor directly.
func ClaimPendingManagedForTest(ctx context.Context, e *Engine, attemptID string) (bool, error) {
	return e.claimPendingManagedFor(ctx, attemptID)
}

// SetAttemptRecoveryLockedHookForTest fires once attemptID's per-attempt recovery lock is held.
func SetAttemptRecoveryLockedHookForTest(e *Engine, hook func(string)) {
	e.onAttemptRecoveryLockedForTest = hook
}

// TryLockAttemptRecoveryForTest reports whether attemptID's recovery lock is free, releasing it if so.
func TryLockAttemptRecoveryForTest(e *Engine, attemptID string) bool {
	v, _ := e.recoveryLocks.LoadOrStore(attemptID, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	if !mu.TryLock() {
		return false
	}
	mu.Unlock()
	return true
}

// WaiterCountForTest reports how many WaitForEvent/Start subscribers attemptID currently has registered.
func WaiterCountForTest(e *Engine, attemptID string) int {
	v, ok := e.waiters.Load(attemptID)
	if !ok {
		return 0
	}
	wg := v.(*waiterGroup)
	wg.mu.Lock()
	defer wg.mu.Unlock()
	return len(wg.subs)
}
