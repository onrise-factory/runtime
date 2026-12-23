package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"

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
//     earliest of its own declared canonical steps (ManagedLaunchSteps,
//     in fixed stage order) not yet genuinely, lawfully completed. One
//     live token spans several canonical steps in turn, so step
//     membership alone is not enough: step 1 while step 0 has not
//     genuinely completed is refused, writing nothing, even when step
//     0's own path already exists -- a path existing is never itself
//     trusted progression, whether empty, a record short of
//     ownership.Complete, or a regular file/symlink where a directory
//     belongs. Only a genuine ownership.Record at step 0's own launch
//     directory, read back through ownership.Acquire+Lock.Read (never a
//     bare stat), Phase == ownership.Complete, Generation matching this
//     attempt's durably bound value, counts. A step already itself
//     holding any evidence at all is refused too, not replayed here;
//   - the attempt's generation is already durably bound (read-only,
//     never minted here); and
//   - ctx, the dispatch's own trusted context (se, e.stepExecs' live
//     entry -- never whatever ctx the caller passed), and that entry's
//     continued presence under attemptID are all still true at the
//     decision point, checked last. A step that itself genuinely
//     returns only deletes its stepExecs entry (beginStepExec's cleanup
//     never cancels; only Cancel does), so ctx.Err()/se.ctx.Err() alone
//     would miss that; re-loading stepExecs and requiring the identical
//     *stepExecution pointer closes it, and also closes a different
//     dispatch for attemptID having since begun and replaced the entry.
//     A caller hiding a stale or cancelled parent behind a context
//     detached from the real chain, but still carrying its token value,
//     is still caught by se.ctx itself.
//
// Because the token lives on this Engine's own in-memory e.stepExecs, a
// token minted by one Engine instance (one home) never satisfies
// another's AdmitStepLaunch, even for identical IDs: nothing to
// substitute across runs, homes, attempts or steps by generation or ID.
//
// The launch-ordering check is scoped to fresh admission only: it
// denies a second first-time launch of the same step, not a lawful
// recovery-authorized replay of one already fenced -- recovery has its
// own, separate proof (proveManagedLaunches/AdmitManagedAttempt) for
// that, never attempted or foreclosed here. Every check is read-only: a
// denial never writes, signals, or mints anything.
//
// Integration this package alone cannot provide: nothing currently
// wired into this binary ever calls ownership.Lock.Complete. Only
// whatever actually executes a step -- the host adapter, not yet wired
// into this PR (preserved at 91a8cee) -- can supply that evidence: it
// must call ownership.Acquire + Lock.Complete at that step's own
// LaunchDir, with Attempt/Generation set to this attempt's values, only
// once it has independently confirmed the step's process exited
// cleanly, and only before the engine is asked to admit the next
// canonical step. Until that caller exists, this fix refuses
// advancement without genuine evidence; it cannot manufacture that
// evidence itself.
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
	// current step is exactly the first one not yet genuinely
	// completed. A later canonical step is refused out of turn even
	// though it is a genuine member of steps and even though a path
	// already exists at its own launch directory -- existence alone,
	// whatever it is (an empty directory, a mid-flight record, a
	// regular file, a symlink), is never trusted stage progression.
	found := false
	for _, s := range steps {
		dir, dirErr := ownership.LaunchDir(e.home, attemptID, s)
		if dirErr != nil {
			return Admission{}, dirErr
		}
		if s == step {
			if _, statErr := os.Stat(dir); statErr == nil {
				return Admission{}, ErrStepNotAdmitted // something already exists here, not a replay here
			} else if !os.IsNotExist(statErr) {
				return Admission{}, statErr
			}
			found = true
			break
		}
		if !e.stepGenuinelyCompleted(ctx, dir, generation) {
			return Admission{}, ErrStepNotAdmitted // s is out of turn's predecessor, not genuinely done
		}
	}
	if !found {
		return Admission{}, ErrStepNotAdmitted
	}
	if v2, ok := e.stepExecs.Load(attemptID); !ok || v2.(*stepExecution) != se {
		return Admission{}, ErrStepNotAdmitted
	}
	if ctx.Err() != nil || se.ctx.Err() != nil {
		return Admission{}, ErrStepNotAdmitted
	}
	return Admission{generation: generation, step: step}, nil
}

// stepGenuinelyCompleted reports whether dir holds real evidence -- an
// ownership.Record read back through ownership.Acquire+Lock.Read, never
// a bare stat -- that this step genuinely completed under generation:
// Phase == ownership.Complete, Generation == generation. record.Attempt
// == filepath.Base(dir) restates an invariant Read already enforces
// (Record.Attempt is the launch's own identity, never the business
// attempt ID), matching engine.go's own existing recovery check. Any
// other outcome -- missing path, non-directory, lock contention, any
// other phase -- reports false, never an error: absent or ambiguous
// evidence is exactly "not completed," the safe default.
func (e *Engine) stepGenuinelyCompleted(ctx context.Context, dir string, generation uint64) bool {
	lock, err := ownership.Acquire(ctx, dir)
	if err != nil {
		return false
	}
	defer func() { _ = lock.Close() }()
	record, err := lock.Read()
	if err != nil {
		return false
	}
	return record.Phase == ownership.Complete && record.Attempt == filepath.Base(dir) && record.Generation == generation
}
