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

// ErrAttemptRunMismatch means attemptID isn't runID's own; nothing is mutated.
var ErrAttemptRunMismatch = errors.New("engine: attempt does not belong to the given run")

// ErrAttemptUnknown means runID/attemptID has no row or intent to recover.
var ErrAttemptUnknown = errors.New("engine: no recoverable attempt for this run and attempt ID")

// ErrAttemptRecoverySharedExecutor means attemptID's dead executor also
// owns another PENDING workflow, or is still live; nothing is touched.
var ErrAttemptRecoverySharedExecutor = errors.New("engine: attempt's executor cannot be recovered in isolation")

// RecoverAttempt is Recover's narrow, always-fresh counterpart,
// parking an unprovable managed attempt at needs_reconcile instead.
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
// moves the run to needs_reconcile instead of guessing. Never launches DBOS.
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

// ensureLaunchedForAttempt shares the one-shot Launch, never the
// generic sweep, then claims and recovers only attemptID's own stake.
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

// lockAttemptRecovery serializes ensureLaunchedForAttempt per attemptID,
// so one caller's failure can't release a claim another's success needs.
func (e *Engine) lockAttemptRecovery(attemptID string) func() {
	v, _ := e.recoveryLocks.LoadOrStore(attemptID, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// claimPendingManagedFor is claimPendingManaged's single-attempt
// counterpart, atomic under claimsMu so callers never both see fresh.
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

// releaseManagedClaim undoes a claim just taken for an attempt whose
// executor recovery then failed closed; no-op if not held.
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

// recoverInactiveExecutorForAttempt recovers attemptID's own row if
// PENDING under a different, exclusively-owning executor; else fails closed.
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
