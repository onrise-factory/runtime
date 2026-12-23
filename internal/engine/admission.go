package engine

import (
	"context"
	"errors"
	"os"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/ownership"
)

// ErrStepNotAdmitted means AdmitStepLaunch found no genuine evidence for
// this run/attempt/step: ctx did not carry this attempt's own, live
// dispatch token, no matching Store row, a non-current or terminal
// (cancelled/succeeded/failed) run, no bound generation, a non-canonical
// (foreign) step, or a step already launched.
var ErrStepNotAdmitted = errors.New("engine: step launch not admitted")

// Admission is the one value AdmitStepLaunch can produce: proof that
// exactly this run/attempt/step was genuinely admitted, carrying the
// durable generation a grant may be minted from. Fields are unexported
// so nothing outside this package can construct or forge one -- a bare
// uint64 a caller independently read (ownership.ReadGeneration is
// public) is never mistakable for this.
type Admission struct {
	generation uint64
}

// Generation returns the durable generation this Admission verified.
func (a Admission) Generation() uint64 { return a.generation }

// AdmitStepLaunch is the one trusted check a per-step grant may be
// minted from, for a fresh (first-ever) launch of step. Non-terminal is
// not dispatched: caller-supplied IDs, a matching Store row, a durably
// bound generation and a merely-live run are each individually
// forgeable or re-derivable by anyone who only knows plausible strings
// and calls from an unrelated context (context.Background() included) --
// none of them, alone or combined, is authority. AdmitStepLaunch instead
// requires all of:
//
//   - ctx carries attemptID's own current dispatch token -- the one
//     beginStepExec embedded into the exact context core.Executor.Run
//     itself received for this attempt's one in-flight invocation, still
//     live in e.stepExecs. This is inseparable from genuine engine
//     dispatch: unreachable from any other context, a stale token from a
//     step that already returned (its stepExecs entry is deleted), or by
//     naming a different attemptID than the token's own;
//   - a real attempts row for runID/attemptID/baseCommit, written by
//     this Engine's own Start, never a caller's claim;
//   - the run is not terminal (not cancelled, succeeded or failed) --
//     a non-current, cancelled or finished run never admits a further
//     step, foreclosing both of those cases and the "foreign step on a
//     dead run" variant in one check;
//   - step is among this attempt's own declared canonical steps (the
//     executor's ManagedLaunchSteps), foreclosing a step foreign to
//     this attempt even on a still-live run;
//   - the attempt's generation is already durably bound (read-only,
//     never minted here); and
//   - no launch directory exists for this run/attempt/step yet.
//
// Because the dispatch token lives on this Engine's own in-memory
// e.stepExecs, a token minted by one Engine instance (one home) never
// satisfies another instance's AdmitStepLaunch, even for identical
// IDs: there is nothing to substitute across runs, homes, attempts or
// steps by raw generation or ID alone.
//
// The launch-directory check is scoped to fresh admission only: it
// denies a second first-time launch of the same step, not a lawful
// recovery-authorized replay of one already fenced. Recovery has its
// own, separate proof (proveManagedLaunches/AdmitManagedAttempt) for
// deciding when a replay is safe; AdmitStepLaunch does not attempt that
// decision and must not be read as permanently foreclosing it. Every
// check here is read-only: a denial never writes, signals, or mints
// anything.
func (e *Engine) AdmitStepLaunch(ctx context.Context, runID, attemptID, baseCommit, step string) (Admission, error) {
	token, ok := ctx.Value(dispatchTokenKey{}).(*dispatchToken)
	if !ok || token == nil || token.attemptID != attemptID {
		return Admission{}, ErrStepNotAdmitted
	}
	v, ok := e.stepExecs.Load(attemptID)
	if !ok {
		return Admission{}, ErrStepNotAdmitted
	}
	se, ok := v.(*stepExecution)
	if !ok || se.token != token {
		return Admission{}, ErrStepNotAdmitted
	}
	var dbBaseCommit string
	if err := e.db.QueryRowContext(ctx, `SELECT base_commit FROM attempts WHERE id = ? AND run_id = ?`, attemptID, runID).Scan(&dbBaseCommit); err != nil || dbBaseCommit != baseCommit {
		return Admission{}, ErrStepNotAdmitted
	}
	var run core.Run
	if err := e.store.WithTx(ctx, func(tx core.StoreTx) error {
		var txErr error
		run, txErr = tx.GetRun(ctx, runID)
		return txErr
	}); err != nil {
		return Admission{}, err
	}
	if run.State.IsTerminal() {
		return Admission{}, ErrStepNotAdmitted
	}
	generation, ok, err := ownership.ReadGeneration(e.home, attemptID)
	if err != nil {
		return Admission{}, err
	}
	if !ok {
		return Admission{}, ErrStepNotAdmitted
	}
	steps, err := e.managedLaunchSteps()
	if err != nil {
		return Admission{}, err
	}
	admitted := false
	for _, s := range steps {
		if s == step {
			admitted = true
			break
		}
	}
	if !admitted {
		return Admission{}, ErrStepNotAdmitted
	}
	launchDir, err := ownership.LaunchDir(e.home, attemptID, step)
	if err != nil {
		return Admission{}, err
	}
	if _, statErr := os.Stat(launchDir); statErr == nil {
		return Admission{}, ErrStepNotAdmitted
	} else if !os.IsNotExist(statErr) {
		return Admission{}, statErr
	}
	return Admission{generation: generation}, nil
}
