package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/ownership"
)

// ErrStepNotAdmitted means AdmitStepLaunch found no genuine evidence:
// no live dispatch token, no matching Store row, a terminal run, no
// bound generation, a foreign step, or a step already launched.
var ErrStepNotAdmitted = errors.New("engine: step launch not admitted")

// StepAdmitter is satisfied by *Engine. pipeline.AdmittedAgent and
// compositeExecutor's own admitter field are typed against it, so
// compositeExecutor's unit tests exercise its own routing decision
// without a real engine. host.Executor.RunAdmitted itself takes a
// concrete *Engine, never this interface, so nothing outside this
// package can satisfy it with a wrapper that fabricates, caches or
// retargets an Admission; pipeline.HostAgent.RunAdmitted type-asserts
// its own StepAdmitter argument down to *Engine first and refuses if
// that fails.
type StepAdmitter interface {
	Home() string
	AdmitStepLaunch(ctx context.Context, runID, attemptID, baseCommit, step string) (Admission, error)
}

// Home returns this Engine's own configured home: e.home, never a
// caller's claim.
func (e *Engine) Home() string { return e.home }

// Admission is the one value AdmitStepLaunch can produce: proof that
// exactly this run/attempt/step was genuinely admitted, carrying the
// durable generation a grant may mint from, and the run, attempt and
// step it was admitted for. Fields are unexported so nothing outside
// this package can forge, retarget or zero-fill one -- a bare uint64
// or string a caller independently holds is never mistakable for
// this, and there is no exported constructor: a consumer can only
// ever hold a value this package itself returned. host.Executor.
// RunAdmitted never holds one past the single AdmitStepLaunch call it
// makes itself (see StepAdmitter): this value is never retained,
// copied, or reused across calls.
type Admission struct {
	runID      string
	attemptID  string
	generation uint64
	step       string
}

// RunID returns the run this Admission was granted under.
func (a Admission) RunID() string { return a.runID }

// AttemptID returns the exact attempt this Admission was granted for.
func (a Admission) AttemptID() string { return a.attemptID }

// Generation returns the durable generation this Admission verified.
func (a Admission) Generation() uint64 { return a.generation }

// Step returns the exact step this Admission was granted for.
func (a Admission) Step() string { return a.step }

// AdmitStepLaunch is the one trusted check a per-step grant may be
// minted from, for a fresh launch of step. Caller-supplied IDs, a
// matching Store row, a bound generation and a merely-live run are
// each forgeable alone; AdmitStepLaunch requires all of:
//
//   - ctx carries attemptID's own live dispatch token -- the one
//     beginStepExec embedded into core.Executor.Run's own context for
//     this attempt's in-flight invocation, still live in e.stepExecs.
//     Unreachable from any other context, a stale token whose step
//     already returned, or a different attemptID;
//   - a real attempts row for runID/attemptID/baseCommit, from this
//     Engine's own Start, never a caller's claim;
//   - the run is not terminal;
//   - step is this attempt's trusted current step: the earliest
//     canonical step (ManagedLaunchSteps order) not yet genuinely
//     completed. One live token spans several steps in turn, so step
//     1 while step 0 has not genuinely completed is refused, writing
//     nothing, even though step 0's own path already exists -- a path
//     existing is never itself trusted progression, empty, short of
//     ownership.Complete, or a file/symlink where a directory belongs.
//     Only a genuine ownership.Record at step 0's own launch
//     directory, read back through ownership.Acquire+Lock.Read (never
//     a bare stat), Phase==ownership.Complete, Generation matching
//     this attempt's bound value, counts. A step already holding any
//     evidence at all is refused too, not replayed;
//   - the generation is already durably bound (read-only, never
//     minted here); and
//   - ctx, se (e.stepExecs' live entry, not the caller's ctx), and
//     that entry's continued presence under attemptID are all still
//     true at the decision point, checked last. A step that genuinely
//     returns only deletes its stepExecs entry (cleanup never
//     cancels), so ctx.Err()/se.ctx.Err() alone would miss that;
//     re-loading stepExecs and requiring the identical *stepExecution
//     pointer closes it. A context detached from the real chain but
//     still carrying its token is still caught by se.ctx itself.
//
// The token lives only on this Engine's in-memory e.stepExecs, so one
// minted by one instance (one home) never satisfies another's, even
// for identical IDs. The ordering check denies only a second
// first-time launch of the same step, not a lawful recovery-authorized
// replay of one already fenced (recovery has its own, separate proof).
// Every check is read-only: a denial never writes, signals or mints.
//
// Integration this package alone cannot provide: this function never
// calls ownership.Lock.Complete itself. Only whatever actually
// executes a step -- host.Executor.RunAdmitted, via StepAdmitter --
// can supply that evidence, once it independently confirms a clean
// exit, before the engine is asked to admit the next step. This fix
// refuses advancement without genuine evidence; it cannot manufacture
// that evidence itself. The Admission returned here is a
// point-in-time verdict, not a lease, and RunAdmitted never treats it
// as one: it calls this function itself, through StepAdmitter, using
// the live ctx its own caller is already inside, and acts on the
// result immediately -- there is no separate caller that mints one
// here and uses it elsewhere, so no later rebinding, fencing, or
// dispatch ending in between is ever possible for it to miss.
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
	// Scan steps in fixed order: the trusted current step is the
	// first not yet genuinely completed; a path merely existing at an
	// earlier step is never itself trusted progression.
	found := false
	for _, s := range steps {
		dir, dirErr := ownership.LaunchDir(e.home, attemptID, s)
		if dirErr != nil {
			return Admission{}, dirErr
		}
		if s == step {
			// Lstat, never Stat: Stat follows a symlink and reports a
			// dangling one as absent, even though an entry genuinely
			// exists at dir's own path -- never "nothing here yet".
			if _, statErr := os.Lstat(dir); statErr == nil {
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
	// Consume this step's one-use authority here, engine-owned on se
	// itself, as the last check before minting: two concurrent
	// AdmitStepLaunch calls for the same step, from any caller or
	// *host.Executor, can never both pass this LoadOrStore, closing the
	// race a per-Executor claims map alone cannot (that gate only ever
	// sees calls funneled through one Executor instance). se.claimedSteps
	// lives only as long as se does, so a later, genuinely new dispatch
	// for this same attempt starts unclaimed.
	if _, already := se.claimedSteps.LoadOrStore(step, struct{}{}); already {
		return Admission{}, ErrStepNotAdmitted
	}
	return Admission{runID: runID, attemptID: attemptID, generation: generation, step: step}, nil
}

// AttemptManagedAndAdmitted reports whether attemptID's own durable
// row is a managed one -- bindManagedAttempt's row, written only
// under WithManagedGeneration, never saveAttemptRow's legacy,
// unmanaged row -- and this process has already verified its
// recovery binding (AdmitManagedAttempt, or Recover's own
// replay-safety check over ownership.Recover). A host.Executor
// configured with WithManagedHost requires this before ever acting:
// AdmitStepLaunch's own checks above admit a step regardless of
// managed status, since that is a distinct property this method
// alone answers for.
func (e *Engine) AttemptManagedAndAdmitted(attemptID string) (bool, error) {
	managed, err := e.isAttemptManagedNow(attemptID)
	if err != nil {
		return false, err
	}
	return managed && e.isAttemptAdmittedNow(attemptID), nil
}

// stepGenuinelyCompleted reports whether dir holds real evidence,
// never a bare stat, that this step genuinely completed under
// generation: Phase==ownership.Complete, Generation==generation.
// AcquireReadOnly, never Acquire, opens the lock, so a missing lock
// file -- even with its record still present -- is an open error, not
// silently created. Any other outcome reports false, never an error.
func (e *Engine) stepGenuinelyCompleted(ctx context.Context, dir string, generation uint64) bool {
	lock, err := ownership.AcquireReadOnly(ctx, dir)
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
