package engine

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"time"

	tdbos "github.com/dbos-inc/dbos-transact-golang/dbos"

	"github.com/onrise-factory/runtime/internal/core"
)

// attemptInput is the workflow's checkpointed input: just the attempt ID.
// Everything else the workflow needs is loaded from this package's own
// attemptRow bookkeeping, so the same input works whether this is a fresh
// Start in this process or a replay DBOS's own Launch() drives in a
// different one.
type attemptInput struct {
	AttemptID string
}

// attemptResult is the workflow's checkpointed return value.
type attemptResult struct {
	Done bool
}

// approvalDecision is one approval or rejection delivered to an attempt
// waiting at its gate.
type approvalDecision struct {
	Gate     string `json:"gate"`
	Approver string `json:"approver"`
	Approved bool   `json:"approved"`
}

// ensureEngineTables creates this package's own bookkeeping table in the
// shared onrise.db file, independent of (and never conflicting with)
// either DBOS's own dbos_*-prefixed system tables or the Store's
// migration-tracked tables (AC7). A row is never deleted once written:
// Send's idempotent-duplicate check (fix round 3, S06) and Cancel's
// terminal-run no-op (S07) both need to tell, after a run has already
// reached a terminal state, whether a given decision was the one that
// got it there — information that is gone the moment the row is. An
// already-finished attempt's row is harmless for Recover to see again:
// tdbos.RetrieveWorkflow already finds its (terminal) DBOS workflow and
// Recover does nothing further for it.
func ensureEngineTables(db *sql.DB) error {
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS engine_attempts (
		attempt_id        TEXT PRIMARY KEY,
		run_id            TEXT NOT NULL,
		gate              TEXT NOT NULL,
		base_commit       TEXT NOT NULL,
		work_dir          TEXT NOT NULL,
		decided           INTEGER NOT NULL DEFAULT 0,
		decision_approver TEXT NOT NULL DEFAULT '',
		decision_approved INTEGER NOT NULL DEFAULT 0,
		delivered         INTEGER NOT NULL DEFAULT 0,
		managed           INTEGER NOT NULL DEFAULT 0,
		generation        INTEGER NOT NULL DEFAULT 0
	)`)
	if err != nil {
		return fmt.Errorf("engine: create engine_attempts table: %w", err)
	}
	// Factory #100 Gate 2: additive columns for an onrise.db an older
	// binary created, before the managed marker and generation binding
	// existed. CREATE TABLE IF NOT EXISTS above never adds a column to
	// an already-existing table, so a pre-existing engine_attempts table
	// needs these two added explicitly here; "duplicate column name"
	// means a fresh table (or one already migrated by an earlier Open
	// call) already has them, and is left untouched. ADD COLUMN with a
	// constant DEFAULT backfills every existing row with managed=0,
	// generation=0 -- its column default -- never rewriting or otherwise
	// touching any other column: legacy rows are unchanged.
	for _, alter := range []string{
		`ALTER TABLE engine_attempts ADD COLUMN managed INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE engine_attempts ADD COLUMN generation INTEGER NOT NULL DEFAULT 0`,
	} {
		if _, err := db.Exec(alter); err != nil && !isDuplicateColumnErr(err) {
			return fmt.Errorf("engine: migrate engine_attempts table: %w", err)
		}
	}
	return nil
}

func isDuplicateColumnErr(err error) bool {
	return err != nil && strings.Contains(err.Error(), "duplicate column name")
}

func isUniqueConstraintErr(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

// saveAttemptRow writes row's legacy (unmanaged) bookkeeping: an insert
// for a fresh attempt ID, or -- guarded by the WHERE clause -- an update
// of the same legacy fields for one that already exists, but only while
// that existing row is still unmanaged. If attempt_id already names a
// managed row (bindManagedAttempt bound one), the WHERE's condition is
// false and the UPDATE branch changes nothing, reported back as
// touched=false: this never downgrades or clears a managed attempt's
// marker or generation, no matter how many times it is called for the
// same attempt ID, and never errors doing so -- callers that must treat
// a guarded no-op as a conflict (Start) check touched themselves; a
// caller that only ever means "write my own legacy fields, and leave a
// managed row alone if there is one" (the harness shim's intent-only
// write) can ignore it.
func (e *Engine) saveAttemptRow(ctx context.Context, row attemptRow) (touched bool, err error) {
	result, err := e.db.ExecContext(ctx,
		`INSERT INTO engine_attempts (attempt_id, run_id, gate, base_commit, work_dir, decided, decision_approver, decision_approved, delivered)
		 VALUES (?, ?, ?, ?, ?, 0, '', 0, 0)
		 ON CONFLICT(attempt_id) DO UPDATE SET
		   run_id = excluded.run_id,
		   gate = excluded.gate,
		   base_commit = excluded.base_commit,
		   work_dir = excluded.work_dir,
		   decided = excluded.decided,
		   decision_approver = excluded.decision_approver,
		   decision_approved = excluded.decision_approved,
		   delivered = excluded.delivered
		 WHERE engine_attempts.managed = 0`,
		row.AttemptID, row.RunID, row.Gate, row.BaseCommit, row.WorkDir,
	)
	if err != nil {
		return false, fmt.Errorf("engine: save attempt %s: %w", row.AttemptID, err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("engine: save attempt %s: %w", row.AttemptID, err)
	}
	return n != 0, nil
}

// bindManagedAttempt persists row's bookkeeping together with an
// explicit managed marker and generation binding, in the single insert
// that creates its engine_attempts row -- atomic with this attempt's own
// intent the same way the rest of that row already is: a crash either
// lands this whole row, managed marker and generation included, or
// lands nothing for this attempt at all. This is Factory #100 Gate 2's
// first approved slice: opt-in and test-only. Nothing in this package
// calls it yet -- Start and Recover remain exactly as before, and this
// never touches DBOS, Launch, or any live workflow.
//
// generation must be the attempt's own, externally minted, non-zero
// ownership generation (internal/ownership's Record.Generation, read
// back from whatever reserved it): callers never invent one here, and
// a zero generation is refused as missing proof (ErrManagedProofRequired),
// never silently treated as "not managed." A row already present for
// row.AttemptID -- managed or legacy -- is left untouched and reported
// as ErrManagedAttemptConflict: this call either creates the one durable
// managed binding for an attempt, or changes nothing.
func (e *Engine) bindManagedAttempt(ctx context.Context, row attemptRow, generation uint64) error {
	if generation == 0 {
		return fmt.Errorf("%w: attempt %s", ErrManagedProofRequired, row.AttemptID)
	}
	result, err := e.db.ExecContext(ctx,
		`INSERT INTO engine_attempts (attempt_id, run_id, gate, base_commit, work_dir, managed, generation, decided, decision_approver, decision_approved, delivered)
		 VALUES (?, ?, ?, ?, ?, 1, ?, 0, '', 0, 0)
		 ON CONFLICT(attempt_id) DO NOTHING`,
		row.AttemptID, row.RunID, row.Gate, row.BaseCommit, row.WorkDir, generation,
	)
	if err != nil {
		if isUniqueConstraintErr(err) {
			return fmt.Errorf("%w: attempt %s", ErrManagedAttemptConflict, row.AttemptID)
		}
		return fmt.Errorf("engine: bind managed attempt %s: %w", row.AttemptID, err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("engine: bind managed attempt %s: %w", row.AttemptID, err)
	}
	if n == 0 {
		return fmt.Errorf("%w: attempt %s", ErrManagedAttemptConflict, row.AttemptID)
	}
	return nil
}

// isAttemptManagedNow re-reads attemptID's managed marker directly from
// engine_attempts, rather than trusting a row loaded earlier in this
// same execution: Managed can be set by a concurrent write (today, only
// a test's MarkManagedForTest; in time, Factory #100 Gate 2's own,
// separate activation work) after this workflow's own runAttempt
// execution already loaded its row but before it reaches one of its
// three finalize points, and a stale "not managed" snapshot must never
// let that execution finalize anyway.
func (e *Engine) isAttemptManagedNow(attemptID string) (bool, error) {
	var managed bool
	err := e.db.QueryRowContext(context.Background(),
		`SELECT managed FROM engine_attempts WHERE attempt_id = ?`, attemptID,
	).Scan(&managed)
	if err != nil {
		return false, fmt.Errorf("engine: check managed marker for attempt %s: %w", attemptID, err)
	}
	return managed, nil
}

// denyManagedAttempt marks runID as needing reconciliation (idempotently,
// via markNeedsReconcile) and returns ErrManagedAttemptUnproven, for a
// managed attempt this package has no ownership-proof check yet to admit
// past this point. Unlike an earlier, abandoned attempt at this guard --
// a durable Recv parked on a topic nothing could ever send on, posing as
// a recoverable, non-terminal wait -- this is an honest terminal DBOS
// outcome paired with an explicit, Store-visible signal: a caller must
// observe core.RunNeedsReconcile, never RunSucceeded/RunFailed, here,
// regardless of what DBOS's own status says. Resuming this same DBOS
// workflow once real proof exists is out of scope for this package (a
// reported safe split): the activation branch that supplies that proof
// re-executes such an attempt via DBOS's own ForkWorkflow/RewindWorkflow
// instead.
func (e *Engine) denyManagedAttempt(ctx context.Context, runID, attemptID string) error {
	if err := e.markNeedsReconcile(ctx, runID); err != nil {
		return err
	}
	return fmt.Errorf("%w: attempt %s", ErrManagedAttemptUnproven, attemptID)
}

func (e *Engine) loadAttemptRow(ctx context.Context, attemptID string) (attemptRow, error) {
	row := attemptRow{AttemptID: attemptID}
	err := e.db.QueryRowContext(ctx,
		`SELECT run_id, gate, base_commit, work_dir, decided, decision_approver, decision_approved, delivered, managed, generation FROM engine_attempts WHERE attempt_id = ?`, attemptID,
	).Scan(&row.RunID, &row.Gate, &row.BaseCommit, &row.WorkDir, &row.Decided, &row.DecisionApprover, &row.DecisionApproved, &row.Delivered, &row.Managed, &row.Generation)
	if err != nil {
		if isNoRows(err) {
			return attemptRow{}, err
		}
		return attemptRow{}, fmt.Errorf("engine: load attempt %s: %w", attemptID, err)
	}
	return row, nil
}

// markDecisionDelivered records that attemptID's reserved decision has
// actually been handed to dbos.Send successfully, separately from the
// reservation itself (reserveDecision) — see attemptRow.Delivered (fix
// round 4 pass 2, issue 3).
func (e *Engine) markDecisionDelivered(ctx context.Context, attemptID string) error {
	_, err := e.db.ExecContext(ctx,
		`UPDATE engine_attempts SET delivered = 1 WHERE attempt_id = ?`, attemptID,
	)
	if err != nil {
		return fmt.Errorf("engine: mark decision delivered for attempt %s: %w", attemptID, err)
	}
	return nil
}

// reserveDecision atomically records approver/approved as attemptID's
// one decision, but only if no decision has been reserved for it yet.
// The single conditional UPDATE is its own SQLite transaction,
// serialized by the database against any concurrent reserveDecision for
// the same row: that is what makes two racing Sends for the same
// attempt -- identical or conflicting -- resolve to exactly one winner
// (fix round 4, issue 3), rather than both independently reading
// Decided=false from a stale snapshot and both calling dbos.Send with
// different decisions. ok is false if another call already reserved
// first (including this exact same decision, racing itself); the
// caller must reread the row with loadAttemptRow to learn what won.
func (e *Engine) reserveDecision(ctx context.Context, attemptID, approver string, approved bool) (ok bool, err error) {
	result, err := e.db.ExecContext(ctx,
		`UPDATE engine_attempts SET decided = 1, decision_approver = ?, decision_approved = ? WHERE attempt_id = ? AND decided = 0`,
		approver, approved, attemptID,
	)
	if err != nil {
		return false, fmt.Errorf("engine: reserve decision for attempt %s: %w", attemptID, err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("engine: reserve decision for attempt %s: %w", attemptID, err)
	}
	return n == 1, nil
}

func (e *Engine) listAttempts(ctx context.Context) ([]attemptRow, error) {
	rows, err := e.db.QueryContext(ctx, `SELECT attempt_id, run_id, gate, base_commit, work_dir, decided, decision_approver, decision_approved, delivered, managed, generation FROM engine_attempts`)
	if err != nil {
		return nil, fmt.Errorf("engine: list attempts: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []attemptRow
	for rows.Next() {
		var row attemptRow
		if err := rows.Scan(&row.AttemptID, &row.RunID, &row.Gate, &row.BaseCommit, &row.WorkDir, &row.Decided, &row.DecisionApprover, &row.DecisionApproved, &row.Delivered, &row.Managed, &row.Generation); err != nil {
			return nil, fmt.Errorf("engine: scan attempt row: %w", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("engine: list attempts: %w", err)
	}
	return out, nil
}

// runAttempt is this package's one registered DBOS workflow function. It
// runs on DBOS's own internal goroutine for a fresh Start, and is re-run
// from its last checkpoint by Launch() on every attempt still PENDING
// when this process's Recover (or a later WaitForEvent) runs — including
// in a process that never called Start for this attempt itself, since
// everything runAttempt needs beyond input.AttemptID is loaded fresh from
// this package's own attemptRow bookkeeping, not from in-memory state.
func (e *Engine) runAttempt(ctx tdbos.Context, input attemptInput) (attemptResult, error) {
	defer e.signalWaiter(input.AttemptID, waitSignal{})

	row, err := e.loadAttemptRow(context.Background(), input.AttemptID)
	if err != nil {
		if isNoRows(err) {
			// finishRun already deleted this attempt's bookkeeping row on
			// an earlier execution that reached a terminal state (the
			// documented atomicity gap, AC9: that execution's own result
			// may not have been durably checkpointed by DBOS before a
			// crash, so Launch() replays this function again). There is
			// nothing left to do.
			return attemptResult{Done: true}, nil
		}
		return attemptResult{}, fmt.Errorf("engine: workflow for attempt %s: %w", input.AttemptID, err)
	}

	// RunAsStep and the approval Recv below always run completely
	// unconditionally, never preceded by a new DBOS primitive: both are
	// DBOS steps whose step index is assigned purely by call order
	// within this function (dbos v1.11.0), and any attempt reaching
	// runAttempt with Managed=true already has a DBOS workflow (Start
	// and Recover's own "missing workflow" branch both refuse to start
	// one fresh for a managed row) -- which can only mean it was started
	// while still unmanaged, so whichever of these two steps it already
	// reached is always already durably recorded before Managed is ever
	// set. Inserting a new primitive ahead of either would collide with
	// that recording on replay and error the workflow out (verified
	// empirically against an earlier, abandoned attempt at this guard).
	// The managed marker is instead checked fresh (isAttemptManagedNow,
	// never this function's own possibly-stale row.Managed) at every
	// point below that could run live work or finalize the run.
	result, err := tdbos.RunAsStep(ctx, func(context.Context) (core.StepResult, error) {
		// RunAsStep's own ctx is tied to the DBOS workflow's context, not
		// to a per-step cancellation this package controls directly
		// (fix round 4, issue 2): beginStepExec gives Cancel an
		// independent context and a signal for when the step has
		// actually stopped, tracked under the attempt's own ID so Cancel
		// can find it.
		stepCtx, endStepExec := e.beginStepExec(input.AttemptID)
		defer endStepExec()
		// This closure is DBOS's only caller of the real e.exec.Run, and
		// only runs at all when this step has no checkpoint yet -- a
		// crash before that checkpoint lands, on an attempt later marked
		// managed, would otherwise let it run the real executor unproven
		// on replay (the gap row.Managed captured above cannot catch,
		// since it predates any checkpoint ever existing).
		if managed, merr := e.isAttemptManagedNow(input.AttemptID); merr != nil {
			return core.StepResult{}, merr
		} else if managed {
			return core.StepResult{}, e.denyManagedAttempt(context.Background(), row.RunID, input.AttemptID)
		}
		return e.runStep(stepCtx, row)
	})
	if err != nil {
		return attemptResult{}, err
	}

	if result.Status != core.StepSucceeded {
		if managed, merr := e.isAttemptManagedNow(input.AttemptID); merr != nil {
			return attemptResult{}, merr
		} else if managed {
			return attemptResult{}, e.denyManagedAttempt(context.Background(), row.RunID, input.AttemptID)
		}
		if err := e.finishRun(context.Background(), row, core.RunFailed); err != nil {
			return attemptResult{}, err
		}
		return attemptResult{Done: true}, nil
	}

	if row.Gate == "" {
		if managed, merr := e.isAttemptManagedNow(input.AttemptID); merr != nil {
			return attemptResult{}, merr
		} else if managed {
			return attemptResult{}, e.denyManagedAttempt(context.Background(), row.RunID, input.AttemptID)
		}
		if err := e.finishRun(context.Background(), row, core.RunSucceeded); err != nil {
			return attemptResult{}, err
		}
		return attemptResult{Done: true}, nil
	}

	// ensureState, not updateRunState: on a DBOS replay (a real process
	// restart, or Launch()'s own recovery pass), this plain-code line
	// re-executes every time before Recv is reached, even though the
	// step above is not rerun — without the idempotent check, a second
	// identical transition to a state the run is already durably in
	// would fail core's "no transition from a state to itself" rule and
	// the workflow would end up ERROR instead of still waiting.
	if err := e.ensureState(context.Background(), row.RunID, core.RunWaitingApproval); err != nil {
		return attemptResult{}, err
	}
	e.signalWaiter(input.AttemptID, waitSignal{waitingApproval: true})

	decision, err := tdbos.Recv[approvalDecision](ctx, approvalTopic, approvalRecvTimeout)
	if err != nil {
		return attemptResult{}, err
	}

	// Re-read Managed now, not row.Managed captured when this execution
	// started: a decision reaching this Recv can only have come through
	// Send (which now refuses upfront for a managed attempt, before ever
	// reserving one -- see engine.go) or Recover's own redelivery of a
	// decision reserved earlier, before this attempt was marked managed.
	// Either way, a decision actually arriving here for a managed
	// attempt must never be acted on without proof.
	if managed, merr := e.isAttemptManagedNow(input.AttemptID); merr != nil {
		return attemptResult{}, merr
	} else if managed {
		return attemptResult{}, e.denyManagedAttempt(context.Background(), row.RunID, input.AttemptID)
	}

	final := core.RunSucceeded
	if !decision.Approved {
		final = core.RunFailed
	}
	if err := e.recordApprovalAndFinish(context.Background(), row, decision, final); err != nil {
		return attemptResult{}, err
	}
	return attemptResult{Done: true}, nil
}

// runStep runs row's one step: resetting its worktree to the recorded
// base commit first, if a real git worktree is there to reset (a fake
// Executor's plain temp-dir WorkDir in a unit test never is), then
// calling core.Executor.Run and recording the resulting core.StepResult
// via store.RecordCheckAttempt in the same durable step — matching the
// design's "step result and Store write happen inside the same
// RunAsStep closure" mapping, so a replay never re-runs the step without
// also re-recording (idempotently) the check it produced.
func (e *Engine) runStep(ctx context.Context, row attemptRow) (core.StepResult, error) {
	if err := os.MkdirAll(row.WorkDir, 0o750); err != nil { //nolint:gosec // row.WorkDir is this package's own recorded worktree path, never external input
		return core.StepResult{}, fmt.Errorf("engine: prepare worktree %s: %w", row.WorkDir, err)
	}
	if isGitWorktree(row.WorkDir) {
		if err := resetWorktreeTo(row.WorkDir, row.BaseCommit); err != nil {
			return core.StepResult{}, err
		}
	}

	started := time.Now().UTC()
	result, err := e.exec.Run(ctx, core.StepInput{
		Kind:       core.StepRunAgent,
		WorkDir:    row.WorkDir,
		Transcript: nil,
		RunID:      row.RunID,
		StepID:     runAgentCheckName,
		AttemptID:  row.AttemptID,
	})
	if err != nil {
		return core.StepResult{}, err
	}

	check := core.CheckAttempt{
		Name:      runAgentCheckName,
		Attempt:   core.AttemptID(row.AttemptID),
		Passed:    result.Status == core.StepSucceeded,
		StartedAt: started,
		EndedAt:   time.Now().UTC(),
	}
	if err := e.store.WithTx(context.Background(), func(tx core.StoreTx) error {
		return tx.RecordCheckAttempt(context.Background(), row.RunID, check)
	}); err != nil {
		return core.StepResult{}, err
	}
	return result, nil
}

// finishRun moves row's run to its terminal state, idempotently (see
// ensureState). The bookkeeping row itself is kept, not deleted: Send's
// duplicate-decision check (S06) and Cancel's terminal-run no-op (S07)
// both need it to stay readable after the run is terminal, and a
// terminal attempt's row is harmless for Recover to see again — it
// finds the DBOS workflow already exists and does nothing further.
func (e *Engine) finishRun(ctx context.Context, row attemptRow, to core.RunState) error {
	return e.ensureState(ctx, row.RunID, to)
}

// recordApprovalAndFinish records the delivered decision as a counted
// check (RecordCheckAttempt overwrites by (Name, Attempt), so
// redelivery of the identical decision never double-counts it) — the
// decision itself is already durably reserved in this package's own
// bookkeeping by the time Recv ever returns it (Send's reserveDecision
// call, fix round 4 issue 3, always runs before dbos.Send) — then moves
// the run back to RunRunning (the only state RunWaitingApproval may
// transition to before a terminal state) and on to its terminal state.
// If the run is already terminal — an earlier execution of this same
// decision already finished it, and only its own DBOS checkpoint never
// landed before a crash (the documented atomicity gap, AC9) — no
// further state transition is attempted.
func (e *Engine) recordApprovalAndFinish(ctx context.Context, row attemptRow, decision approvalDecision, to core.RunState) error {
	check := core.CheckAttempt{
		Name:      "approval:" + decision.Gate,
		Attempt:   core.AttemptID(row.AttemptID),
		Passed:    decision.Approved,
		StartedAt: time.Now().UTC(),
		EndedAt:   time.Now().UTC(),
	}
	if err := e.store.WithTx(ctx, func(tx core.StoreTx) error {
		return tx.RecordCheckAttempt(ctx, row.RunID, check)
	}); err != nil {
		return err
	}

	run, err := e.getRun(ctx, row.RunID)
	if err != nil {
		return err
	}
	if run.State.IsTerminal() {
		return nil
	}

	if err := e.ensureState(ctx, row.RunID, core.RunRunning); err != nil {
		return err
	}
	return e.finishRun(ctx, row, to)
}

// reportIfTerminal checks attemptID's current DBOS status and reports
// whether it is one of the three terminal states.
func (e *Engine) reportIfTerminal(attemptID string) (bool, error) {
	handle, err := tdbos.RetrieveWorkflow[attemptResult](e.ctx, attemptID)
	if err != nil {
		return false, err
	}
	st, err := handle.GetStatus()
	if err != nil {
		return false, err
	}
	switch st.Status {
	case tdbos.WorkflowStatusSuccess, tdbos.WorkflowStatusError, tdbos.WorkflowStatusCancelled:
		return true, nil
	default:
		return false, nil
	}
}

// awaitTerminal polls reportIfTerminal briefly for DBOS's own bookkeeping
// to catch up with a workflow this process just watched finish, rather
// than assuming it already has the instant the workflow function
// returned.
func (e *Engine) awaitTerminal(attemptID string) error {
	deadline := time.Now().Add(2 * time.Second)
	for {
		done, err := e.reportIfTerminal(attemptID)
		if err != nil {
			return err
		}
		if done {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("engine: workflow %s did not reach a terminal status after completing", attemptID)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
