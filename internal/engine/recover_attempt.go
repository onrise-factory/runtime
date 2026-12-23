package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"

	tdbos "github.com/dbos-inc/dbos-transact-golang/dbos"

	"github.com/onrise-factory/runtime/internal/core"
)

// ErrAttemptRunMismatch means attemptID does not belong to runID in this
// package's own bookkeeping. Returned before any mutation or DBOS Launch.
var ErrAttemptRunMismatch = errors.New("engine: attempt does not belong to the given run")

// ErrAttemptUnknown means no attemptRow and no matching unfinished
// core.Store intent exist for runID and attemptID. Nothing was mutated.
var ErrAttemptUnknown = errors.New("engine: no recoverable attempt for this run and attempt ID")

// ErrAttemptRecoverySharedExecutor means attemptID's executor also
// owns another attempt's PENDING workflow (DBOS recovers only by
// executor ID), or is still live. Nothing on it is touched.
var ErrAttemptRecoverySharedExecutor = errors.New("engine: attempt's executor cannot be recovered in isolation")

// RecoverAttempt is Recover's narrow counterpart: a process that knows
// exactly which run and attempt it owns resumes that one, scoped to
// exactly runID and attemptID, without scanning every row.
//
// Validation runs before any side effect: a mismatch or unknown pair
// returns before DBOS Launch, any claim, or any executor recovery.
// Once validated, it ensures the Engine's one-time Launch has run
// (launchOnce, shared with Start/WaitForEvent/Recover), then
// re-evaluates attemptID's own claim and executor recovery fresh on
// every call -- never cached. A claim freshly acquired here is
// released again if the recovery that follows it fails closed.
//
// A managed attempt whose ownership cannot be (re-)proven safe to
// replay is parked at needs_reconcile before any dispatch or message.
func (e *Engine) RecoverAttempt(ctx context.Context, runID, attemptID string) error {
	row, err := e.loadAttemptRow(ctx, attemptID)
	if err != nil {
		if !isNoRows(err) {
			return err
		}
		return e.recoverMissingAttemptRow(ctx, runID, attemptID)
	}
	if row.RunID != runID {
		return fmt.Errorf("%w: attempt %s belongs to run %s", ErrAttemptRunMismatch, attemptID, row.RunID)
	}

	if err := e.ensureLaunchedForAttempt(ctx, attemptID); err != nil {
		return err
	}

	run, err := e.getRun(ctx, runID)
	if err != nil {
		return err
	}
	if run.State.IsTerminal() {
		return nil
	}

	if row.Managed && !e.isAttemptAdmittedNow(attemptID) {
		if e.hasClaim(attemptID) && e.proveManagedLaunches(ctx, row) {
			e.admitted.Store(attemptID, row.Generation)
		}
	}
	// Verified admission gates both dispatch and decision delivery
	// below, uniformly -- not only the dispatch branch.
	if row.Managed && !e.isAttemptAdmittedNow(attemptID) {
		return e.markNeedsReconcile(ctx, runID)
	}

	if _, err := tdbos.RetrieveWorkflow[attemptResult](e.ctx, attemptID); err != nil {
		if !errors.Is(err, tdbos.ErrNonExistentWorkflow) {
			return err
		}
		if err := e.ensureRunning(ctx, runID); err != nil {
			return err
		}
		if _, werr := tdbos.RunWorkflow(e.ctx, e.runAttempt, attemptInput{AttemptID: attemptID}, tdbos.WithWorkflowID(attemptID)); werr != nil {
			return werr
		}
	}

	if row.Decided && !row.Delivered {
		run, err := e.getRun(ctx, runID)
		if err != nil {
			return err
		}
		if run.State == core.RunWaitingApproval {
			if err := e.deliverAndMarkDecision(ctx, attemptID, row.Gate, row.DecisionApprover, row.DecisionApproved); err != nil {
				return err
			}
		}
	}
	return nil
}

// recoverMissingAttemptRow handles a crash between Start's two writes:
// core.Store's intent exists but no attemptRow does, so the run moves
// to needs_reconcile instead of being guessed at. Never launches DBOS.
func (e *Engine) recoverMissingAttemptRow(ctx context.Context, runID, attemptID string) error {
	var state string
	err := e.db.QueryRowContext(ctx, `
		SELECT r.state FROM attempts a
		JOIN runs r ON r.id = a.run_id
		WHERE a.id = ? AND a.run_id = ? AND r.state IN ('queued', 'running', 'waiting_approval')
	`, attemptID, runID).Scan(&state)
	if err != nil {
		if isNoRows(err) {
			return fmt.Errorf("%w: run %s attempt %s", ErrAttemptUnknown, runID, attemptID)
		}
		return fmt.Errorf("engine: load unfinished store attempt %s: %w", attemptID, err)
	}
	return e.markNeedsReconcile(ctx, runID)
}

// ensureLaunchedForAttempt shares the one-shot Launch with
// Start/WaitForEvent/Recover, but never their generic sweep; it then
// claims and recovers only attemptID's own stake, fresh every call.
func (e *Engine) ensureLaunchedForAttempt(ctx context.Context, attemptID string) error {
	if err := e.ensureEngineLaunchedOnly(); err != nil {
		return err
	}
	unlock := e.lockAttemptRecovery(attemptID)
	defer unlock()
	if e.onAttemptRecoveryLockedForTest != nil {
		e.onAttemptRecoveryLockedForTest(attemptID)
	}

	freshlyClaimed, err := e.claimPendingManagedFor(ctx, attemptID)
	if err != nil {
		return err
	}
	if err := e.recoverInactiveExecutorForAttempt(ctx, attemptID); err != nil {
		if freshlyClaimed {
			_ = e.releaseManagedClaim(attemptID)
		}
		return err
	}
	return nil
}

// lockAttemptRecovery serializes ensureLaunchedForAttempt's whole
// claim-recover-release sequence per attemptID: two concurrent
// RecoverAttempt(attemptID) calls can no longer interleave such that
// one's failure releases a claim the other's in-flight or completed
// success now depends on. Unrelated attempts never share a lock.
func (e *Engine) lockAttemptRecovery(attemptID string) func() {
	v, _ := e.recoveryLocks.LoadOrStore(attemptID, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// claimPendingManagedFor is claimPendingManaged's single-attempt
// counterpart: claims attemptID's lock only if managed and not yet
// terminal, never touching another attempt's claim. The check and set
// are one atomic step under claimsMu (inlined from claimManaged, not
// composed from a separate hasClaim call), so concurrent callers for
// the same attemptID -- racing RecoverAttempt calls, or this and
// another claimManaged caller like AdmitManagedAttempt -- can never
// both see themselves as fresh; freshlyClaimed is true for at most one.
func (e *Engine) claimPendingManagedFor(ctx context.Context, attemptID string) (freshlyClaimed bool, err error) {
	row, err := e.loadAttemptRow(ctx, attemptID)
	if err != nil {
		if isNoRows(err) {
			return false, nil
		}
		return false, err
	}
	if !row.Managed {
		return false, nil
	}
	run, err := e.getRun(ctx, row.RunID)
	if err != nil {
		return false, err
	}
	if run.State.IsTerminal() {
		return false, nil
	}
	e.claimsMu.Lock()
	defer e.claimsMu.Unlock()
	if e.claims[attemptID] != nil {
		return false, nil
	}
	claim, ok, lockErr := tryExecutorLock(e.home, "managed:"+attemptID)
	if lockErr != nil || !ok {
		return false, fmt.Errorf("engine: managed attempt %s is claimed by another engine", attemptID)
	}
	e.claims[attemptID] = claim
	return true, nil
}

// releaseManagedClaim releases attemptID's lock if held (no-op
// otherwise) -- only to undo a claim just taken for an attempt whose
// executor recovery then failed closed.
func (e *Engine) releaseManagedClaim(attemptID string) error {
	e.claimsMu.Lock()
	claim, ok := e.claims[attemptID]
	if ok {
		delete(e.claims, attemptID)
	}
	e.claimsMu.Unlock()
	if !ok {
		return nil
	}
	return unlockExecutor(claim)
}

// recoverInactiveExecutorForAttempt inspects only attemptID's own
// workflow_status row (DBOS recovers only by executor ID): not
// PENDING, or already this Engine's own executor, is a no-op. PENDING
// under a different, exclusively-owning executor is recovered; shared
// or still live returns ErrAttemptRecoverySharedExecutor untouched.
func (e *Engine) recoverInactiveExecutorForAttempt(ctx context.Context, attemptID string) error {
	var executorID, status string
	var version sql.NullString
	err := e.db.QueryRowContext(ctx,
		"SELECT executor_id, status, application_version FROM workflow_status WHERE workflow_uuid = ? AND (application_name = ? OR application_name IS NULL)",
		attemptID, appName,
	).Scan(&executorID, &status, &version)
	if err != nil {
		if isNoRows(err) {
			return nil
		}
		return fmt.Errorf("engine: load workflow status for attempt %s: %w", attemptID, err)
	}
	if status != "PENDING" || executorID == e.ctx.GetExecutorID() {
		return nil
	}

	if err := e.failClosedIfExecutorShared(ctx, executorID, attemptID); err != nil {
		return err
	}

	owner, acquired, err := tryExecutorLock(e.home, executorID)
	if err != nil {
		return err
	}
	if !acquired {
		return fmt.Errorf("%w: executor %s has a live owner", ErrAttemptRecoverySharedExecutor, executorID)
	}

	// Re-verify under the lock: a PENDING workflow may have landed since.
	if err := e.failClosedIfExecutorShared(ctx, executorID, attemptID); err != nil {
		return errors.Join(err, unlockExecutor(owner))
	}
	if version.Valid && version.String != e.ctx.GetApplicationVersion() {
		return errors.Join(fmt.Errorf("engine: incompatible pending workflow %s on executor %s; recovery left pending", attemptID, executorID), unlockExecutor(owner))
	}

	_, err = tdbos.RecoverWorkflows[attemptResult](e.ctx, []string{executorID})
	return errors.Join(err, unlockExecutor(owner))
}

// failClosedIfExecutorShared errors if executorID owns any PENDING
// workflow other than attemptID's own.
func (e *Engine) failClosedIfExecutorShared(ctx context.Context, executorID, attemptID string) error {
	var n int
	err := e.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM workflow_status WHERE executor_id = ? AND status = 'PENDING' AND workflow_uuid <> ? AND (application_name = ? OR application_name IS NULL)",
		executorID, attemptID, appName,
	).Scan(&n)
	if err != nil {
		return fmt.Errorf("engine: count pending workflows on executor %s: %w", executorID, err)
	}
	if n > 0 {
		return fmt.Errorf("%w: executor %s also owns %d other pending workflow(s)", ErrAttemptRecoverySharedExecutor, executorID, n)
	}
	return nil
}
