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
// durable generation a grant may be minted from and the exact step it
// was admitted for. Fields are unexported so nothing outside this
// package can construct or forge one, or silently retarget it at a
// different step -- a bare uint64 a caller independently read
// (ownership.ReadGeneration is public) is never mistakable for this.
type Admission struct {
	generation uint64
	step       string
}

// Generation returns the durable generation this Admission verified.
func (a Admission) Generation() uint64 { return a.generation }

// Step returns the exact step this Admission was granted for.
func (a Admission) Step() string { return a.step }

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
//   - step is exactly this attempt's trusted current step: the
//     earliest of its own declared canonical steps (the executor's
//     ManagedLaunchSteps, in their fixed stage order) that has not yet
//     been launched. A live dispatch token is bound only to the
//     attempt, not to any one step, because a single core.Executor.Run
//     invocation may legitimately walk several canonical steps in
//     turn -- so step membership alone is not enough: asking ahead of
//     turn (e.g. step 1 while step 0 has not yet launched, even though
//     1 is a genuine canonical step and 1's own launch directory is
//     still empty) is refused without writing anything, and asking for
//     a step already launched is refused too, not replayed here;
//   - the attempt's generation is already durably bound (read-only,
//     never minted here); and
//   - ctx (the caller-supplied context) and the dispatch's own trusted
//     context (e.stepExecs' live entry, not whatever ctx the caller
//     passed) are both still live at the moment of decision -- checked
//     last, so a cancellation delivered at any point during these
//     checks, including one a caller tries to hide by presenting a
//     context detached from the real dispatch's cancellation chain but
//     still carrying its token value, still denies.
//
// Because the dispatch token lives on this Engine's own in-memory
// e.stepExecs, a token minted by one Engine instance (one home) never
// satisfies another instance's AdmitStepLaunch, even for identical
// IDs: there is nothing to substitute across runs, homes, attempts or
// steps by raw generation or ID alone.
//
// The launch-directory ordering is scoped to fresh admission only: it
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
	// Scan canonical steps in their fixed stage order: the trusted
	// current step is exactly the first one not yet launched. A later
	// canonical step is refused out of turn even though it is a genuine
	// member of steps and its own directory is empty, closing the gap
	// where a live, attempt-scoped (not step-scoped) token could
	// otherwise admit any not-yet-launched step regardless of order.
	found := false
	for _, s := range steps {
		dir, dirErr := ownership.LaunchDir(e.home, attemptID, s)
		if dirErr != nil {
			return Admission{}, dirErr
		}
		if _, statErr := os.Stat(dir); statErr == nil {
			if s == step {
				return Admission{}, ErrStepNotAdmitted // already launched, not a replay here
			}
			continue // s already launched; the current step is later
		} else if !os.IsNotExist(statErr) {
			return Admission{}, statErr
		}
		if s != step {
			return Admission{}, ErrStepNotAdmitted // step is out of turn
		}
		found = true
		break
	}
	if !found {
		return Admission{}, ErrStepNotAdmitted
	}
	if ctx.Err() != nil || se.ctx.Err() != nil {
		return Admission{}, ErrStepNotAdmitted
	}
	return Admission{generation: generation, step: step}, nil
}
