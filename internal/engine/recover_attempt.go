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
// already knows exactly which run and attempt it owns -- a pipeline
// restarting a single managed attempt, for instance -- resumes that one
// attempt without Recover's own scan over every row this package's
// bookkeeping or core.Store currently holds. Everything it does -- the
// ownership-verified admission check, the missing-workflow dispatch and
// the pending-decision redelivery -- is scoped to exactly runID and
// attemptID: no other attempt is admitted, redelivered, dispatched or
// moved to needs_reconcile by this call, and it never re-creates a run
// via Start nor lets one attempt's recovery dispatch or resume a
// different one's workflow.
//
// Validation happens before any side effect: loadAttemptRow (or, for an
// attempt this package has no row for yet, a read-only check of
// core.Store's own intent) runs first, and a mismatch or unknown pair
// returns its error immediately -- before this call has triggered DBOS
// Launch, claimed any managed-attempt lock, or touched any executor's
// PENDING workflows.
//
// Once validated, RecoverAttempt triggers this Engine's one-time DBOS
// bootstrap (shared with Start, WaitForEvent and Recover -- launchOnce
// fires at most once per Engine no matter which caller wins the race),
// but -- when this call is the one that wins that race -- scoped to
// attemptID alone: only attemptID's own managed-attempt claim is
// attempted (never another attempt's independent claim, live or not),
// and only attemptID's own PENDING workflow's executor is claimed and
// recovered, and only when that executor owns no other attempt's
// PENDING workflow at all (ErrAttemptRecoverySharedExecutor otherwise --
// DBOS can only recover an executor's PENDING workflows as a whole, so
// an inseparable group fails closed rather than silently replaying
// every attempt on it). If ensureLaunched already ran first via a
// different caller, this is a no-op that returns its cached result, and
// a later WaitForEvent, Send, Cancel or Close on the same Engine behave
// exactly as they already do today -- this method never reopens or
// repeats DBOS's own one-time Launch.
//
// A managed attempt whose ownership cannot be (re-)proven safe to
// replay in this process -- including one already admitted in an
// earlier, crashed process, since admission is never persisted -- is
// parked at needs_reconcile before any dispatch or message: no
// RunWorkflow call and no decision delivery are ever reached for it,
// and an already-reserved, undelivered decision is left exactly
// undelivered.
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

// recoverMissingAttemptRow handles RecoverAttempt's call for an attempt
// this package's own bookkeeping has no row for at all. It is the
// single-row equivalent of Recover's own listUnfinishedStoreAttempts scan
// (fix round 4, issue 1), scoped to exactly runID and attemptID: a crash
// between Start's two writes leaves core.Store's intent durably recorded
// with no attemptRow to resume from, so the run is moved to
// needs_reconcile instead of guessed at. If core.Store never recorded
// this runID+attemptID pair either, there is nothing to recover and
// nothing is mutated. Neither branch needs DBOS launched at all -- there
// is no workflow to dispatch or query in either case -- so this never
// triggers ensureLaunchedForAttempt.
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

// ensureLaunchedForAttempt is ensureLaunched's single-attempt
// counterpart, sharing the same launchOnce every caller does: whichever
// of Start, WaitForEvent, Recover or RecoverAttempt reaches launchOnce.Do
// first decides which body actually runs, and every later caller --
// including a later RecoverAttempt for a different attempt -- gets that
// same cached result back. When this call is the one that wins the
// race, its body claims and recovers only attemptID's own stake in the
// shared home (claimPendingManagedFor, recoverInactiveExecutorForAttempt),
// never every other attempt's, before calling the one, shared
// tdbos.Context.Launch.
func (e *Engine) ensureLaunchedForAttempt(ctx context.Context, attemptID string) error {
	if e.onLaunchAttempt != nil {
		e.onLaunchAttempt()
	}
	e.launchOnce.Do(func() {
		if err := e.claimPendingManagedFor(ctx, attemptID); err != nil {
			e.launchErr = err
			return
		}
		if e.prelaunchCheck != nil {
			if err := e.prelaunchCheck(); err != nil {
				e.launchErr = err
				return
			}
		}
		e.launchErr = e.ctx.Launch()
		if e.launchErr == nil {
			e.launchErr = e.recoverInactiveExecutorForAttempt(ctx, attemptID)
		}
	})
	return e.launchErr
}

// claimPendingManagedFor is claimPendingManaged's single-attempt
// counterpart (engine.go's own claimPendingManaged claims every
// non-terminal managed row in the home). It claims attemptID's own
// managed-executor lock only if attemptID is itself managed and its run
// is not yet terminal, and never even looks at any other attempt's row,
// managed or not. A different attempt's claim already held by a live,
// independent engine neither blocks this call nor is touched by it.
func (e *Engine) claimPendingManagedFor(ctx context.Context, attemptID string) error {
	row, err := e.loadAttemptRow(ctx, attemptID)
	if err != nil {
		if isNoRows(err) {
			return nil
		}
		return err
	}
	if !row.Managed {
		return nil
	}
	run, err := e.getRun(ctx, row.RunID)
	if err != nil {
		return err
	}
	if run.State.IsTerminal() {
		return nil
	}
	if !e.claimManaged(attemptID) {
		return fmt.Errorf("engine: managed attempt %s is claimed by another engine", attemptID)
	}
	return nil
}

// recoverInactiveExecutorForAttempt is recoverInactiveExecutors' single-
// attempt counterpart. engine.go's own recoverInactiveExecutors claims
// every inactive executor with a PENDING workflow in the home and moves
// every one of its PENDING workflows, for any attempt, back into DBOS's
// own queue -- DBOS's RecoverWorkflows call (and the ReenqueueForRecovery
// it is built on, dbos-transact-golang v1.11.0) has no narrower,
// per-workflow-ID form: it only ever takes executor IDs.
//
// This instead inspects only attemptID's own workflow_status row. If it
// is not PENDING, or is already owned by this Engine's own (freshly
// minted) executor ID, there is nothing to do here -- RecoverAttempt's
// own dispatch-if-missing step covers the rest. If it is PENDING under a
// different executor that owns no other PENDING workflow at all for this
// application, that executor's group is exactly {attemptID}, so claiming
// and recovering it is equivalent to recovering attemptID alone, and
// this does so. If that executor is still live (its lock cannot be
// acquired) or owns any other attempt's PENDING workflow too --
// inseparable, since there is no way to recover one without the other --
// this returns ErrAttemptRecoverySharedExecutor without ever acquiring a
// lock or calling DBOS's RecoverWorkflows: nothing is claimed, nothing
// is moved, and whatever else shares that executor is left exactly
// PENDING as found.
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
