package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	tdbos "github.com/dbos-inc/dbos-transact-golang/dbos"

	"github.com/onrise-factory/runtime/internal/core"
)

// ErrAttemptRunMismatch means RecoverAttempt was asked to recover attemptID
// under a runID that does not match this package's own bookkeeping for it.
// Returned before any mutation, and before this call ever triggers DBOS
// Launch: the mismatched call changes nothing and starts nothing.
var ErrAttemptRunMismatch = errors.New("engine: attempt does not belong to the given run")

// ErrAttemptUnknown means RecoverAttempt found neither this package's own
// attemptRow nor a matching unfinished core.Store intent for runID and
// attemptID together. There is nothing to recover, and nothing was
// mutated or launched.
var ErrAttemptUnknown = errors.New("engine: no recoverable attempt for this run and attempt ID")

// ErrAttemptRecoverySharedExecutor means attemptID's own PENDING DBOS
// workflow sits on an executor this call cannot safely recover alone:
// either that executor also owns another PENDING workflow for a
// different attempt (DBOS has no narrower, per-workflow recovery
// primitive -- recovering the executor would recover that other
// attempt too), or the executor is still live and its lock could not be
// acquired. Returned before any claim or DBOS recovery call: attemptID,
// and whatever else shares that executor, is left exactly PENDING as
// found.
var ErrAttemptRecoverySharedExecutor = errors.New("engine: attempt's executor cannot be recovered in isolation")

// RecoverAttempt is Recover's narrow counterpart: a fresh process that
// already knows exactly which run and attempt it owns resumes that one
// attempt without Recover's own scan over every row. Admission check,
// missing-workflow dispatch and pending-decision redelivery are all
// scoped to exactly runID and attemptID: no other attempt is admitted,
// redelivered, dispatched or parked by this call, and it never
// re-creates a run via Start nor resumes a different attempt's workflow.
//
// Validation runs before any side effect: loadAttemptRow (or, with no
// row yet, a read-only check of core.Store's own intent) runs first, and
// a mismatch or unknown pair returns immediately -- before DBOS Launch,
// any managed-attempt claim, or any executor's PENDING workflows.
//
// Once validated, RecoverAttempt ensures this Engine's one true
// one-time bootstrap has run (DBOS's tdbos.Context.Launch, via the
// single launchOnce every caller -- Start, WaitForEvent, Recover, or an
// earlier RecoverAttempt -- shares). Only that engine initialization is
// ever cached: attemptID's own managed-attempt claim and its own PENDING
// workflow's executor recovery (only when that executor owns no other
// attempt's PENDING workflow -- ErrAttemptRecoverySharedExecutor
// otherwise, since DBOS can only recover an executor's PENDING
// workflows as a whole) both run fresh on every call. A second
// RecoverAttempt for a different attempt is not skipped because an
// earlier one already ran, and a retry for the same attempt, once
// whatever made it fail closed no longer applies, is not permanently
// refused by a cached result. A claim this call freshly acquires is
// released again if the recovery that follows it fails closed, so a
// failed attempt never leaves a claim held for no benefit.
//
// A managed attempt whose ownership cannot be (re-)proven safe to
// replay in this process -- including one already admitted in an
// earlier, crashed process, since admission is never persisted -- is
// parked at needs_reconcile before any dispatch or message: no
// RunWorkflow call and no decision delivery are ever reached for it,
// and an already-reserved, undelivered decision stays undelivered.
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

	// Validated above: row exists and belongs to runID. Only now does
	// this call trigger (or join) this Engine's one-time DBOS bootstrap.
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
	// A managed attempt still unadmitted after that attempt is parked,
	// full stop -- before either a dispatch (its workflow may not even
	// exist yet) or a message (its workflow may already be parked at
	// Recv, waiting on exactly the decision below): verified admission
	// gates both, uniformly, rather than only the dispatch branch.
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

// recoverMissingAttemptRow handles an attempt this package's own
// bookkeeping has no row for at all, scoped to exactly runID and
// attemptID: a crash between Start's two writes leaves core.Store's
// intent durably recorded with no attemptRow to resume from, so the run
// is moved to needs_reconcile instead of guessed at. If core.Store never
// recorded this pair either, nothing is mutated. Neither branch needs
// DBOS launched -- there is no workflow to dispatch or query -- so this
// never triggers ensureLaunchedForAttempt.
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

// ensureLaunchedForAttempt ensures DBOS is launched (ensureEngineLaunchedOnly,
// gated by launchOnce, at most once ever), then claims and recovers
// exactly attemptID's own stake in the shared home, freshly, on every
// call -- never gated by launchOnce, never cached: a second
// RecoverAttempt for a different attempt, or a retry for the same one,
// both re-evaluate from scratch rather than reusing a prior result.
func (e *Engine) ensureLaunchedForAttempt(ctx context.Context, attemptID string) error {
	if err := e.ensureEngineLaunchedOnly(); err != nil {
		return err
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

// ensureEngineLaunchedOnly is the one true engine-wide bootstrap step
// RecoverAttempt shares with Start, WaitForEvent and Recover's own
// ensureLaunched: DBOS's one-shot tdbos.Context.Launch, gated by the
// single e.launchOnce every caller shares -- whichever reaches it first
// decides which body runs, and every later caller gets that cached
// result back. Its body is engine initialization only -- prelaunchCheck
// and Launch, nothing attempt-specific -- since a per-attempt claim or
// recovery run once here would, by launchOnce's own nature, never run
// again for any other attempt this Engine is later asked to recover.
func (e *Engine) ensureEngineLaunchedOnly() error {
	if e.onLaunchAttempt != nil {
		e.onLaunchAttempt()
	}
	e.launchOnce.Do(func() {
		if e.prelaunchCheck != nil {
			if err := e.prelaunchCheck(); err != nil {
				e.launchErr = err
				return
			}
		}
		e.launchErr = e.ctx.Launch()
	})
	return e.launchErr
}

// claimPendingManagedFor is claimPendingManaged's single-attempt
// counterpart (engine.go's own claims every non-terminal managed row in
// the home). It claims attemptID's own managed-executor lock only if
// attemptID is itself managed and its run is not yet terminal, and
// never looks at any other attempt's row. A different attempt's claim
// already held by a live, independent engine neither blocks this call
// nor is touched by it. freshlyClaimed reports whether this call newly
// acquired the lock (false if this Engine already held it), so a
// caller that later fails closed knows whether releasing it is its own
// to do.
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
	alreadyClaimed := e.hasClaim(attemptID)
	if !e.claimManaged(attemptID) {
		return false, fmt.Errorf("engine: managed attempt %s is claimed by another engine", attemptID)
	}
	return !alreadyClaimed, nil
}

// releaseManagedClaim releases attemptID's managed-executor lock if
// held, and is a no-op otherwise. Used only to undo a claim
// ensureLaunchedForAttempt itself just took for an attempt whose
// executor recovery then failed closed -- never for a claim an earlier,
// successful call already relied on.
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

// recoverInactiveExecutorForAttempt is recoverInactiveExecutors' single-
// attempt counterpart. engine.go's own version claims every inactive
// executor with a PENDING workflow and moves every one of its PENDING
// workflows, for any attempt, back into DBOS's queue -- DBOS's
// RecoverWorkflows (dbos-transact-golang v1.11.0) has no narrower,
// per-workflow-ID form, only executor IDs.
//
// This inspects only attemptID's own workflow_status row. If it is not
// PENDING, or already owned by this Engine's own executor ID, there is
// nothing to do -- RecoverAttempt's dispatch-if-missing step covers the
// rest. If it is PENDING under a different executor owning no other
// PENDING workflow for this application, that executor's group is
// exactly {attemptID}, so recovering it is equivalent to recovering
// attemptID alone. If that executor is still live (lock unavailable) or
// owns any other attempt's PENDING workflow too -- inseparable -- this
// returns ErrAttemptRecoverySharedExecutor without ever acquiring a
// lock or calling RecoverWorkflows: nothing moves, and whatever else
// shares that executor stays exactly PENDING.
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

	// Re-verify under the lock: a second PENDING workflow may have
	// landed on this executor between the first check and acquiring its
	// lock, and the version check (matching recoverInactiveExecutors'
	// own incompatible-version handling) needs the lock held too.
	if err := e.failClosedIfExecutorShared(ctx, executorID, attemptID); err != nil {
		return errors.Join(err, unlockExecutor(owner))
	}
	if version.Valid && version.String != e.ctx.GetApplicationVersion() {
		return errors.Join(fmt.Errorf("engine: incompatible pending workflow %s on executor %s; recovery left pending", attemptID, executorID), unlockExecutor(owner))
	}

	_, err = tdbos.RecoverWorkflows[attemptResult](e.ctx, []string{executorID})
	return errors.Join(err, unlockExecutor(owner))
}

// failClosedIfExecutorShared returns ErrAttemptRecoverySharedExecutor if
// executorID owns any PENDING workflow other than attemptID's own, for
// this application.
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
