package core

import (
	"context"
	"errors"
	"io"
)

// ErrNotFound is returned by a Store, StoreTx, BlobStore or EventSource
// method when the run, blob or delivery token named by its argument does
// not exist. Wrap it with fmt.Errorf's %w so errors.Is(err, ErrNotFound)
// reports true.
var ErrNotFound = errors.New("core: not found")

// ErrAlreadyExists is returned by StoreTx.CreateRun when a run with the
// given ID already exists. Wrap it with fmt.Errorf's %w so
// errors.Is(err, ErrAlreadyExists) reports true.
var ErrAlreadyExists = errors.New("core: already exists")

// Store persists runs, attempts and check results with transactional and
// optimistic-concurrency guarantees.
type Store interface {
	// WithTx runs fn in a transaction. If fn returns an error, every write
	// fn made is rolled back and WithTx returns that error unchanged; if
	// the underlying commit itself fails after fn returns nil, WithTx
	// returns the commit error and none of fn's writes are visible. fn
	// must not retain tx beyond the call. WithTx keeps no state of its
	// own between calls: it is only as idempotent as the writes fn makes,
	// so calling it again with an fn that repeats a non-idempotent write
	// repeats that write's effect.
	WithTx(ctx context.Context, fn func(tx StoreTx) error) error
}

// StoreTx is the set of writes and reads available inside a Store
// transaction.
type StoreTx interface {
	// CreateRun creates a new run in RunQueued. Calling it twice with the
	// same run ID is not idempotent: the second call returns an error
	// satisfying errors.Is(err, ErrAlreadyExists) and leaves the first
	// call's run unchanged.
	CreateRun(ctx context.Context, run Run) error

	// GetRun returns the run with the given ID, including its current
	// Version for a later UpdateRunState call, or an error satisfying
	// errors.Is(err, ErrNotFound) if it does not exist. GetRun has no
	// side effect, so calling it again for the same id is always safe to
	// retry.
	GetRun(ctx context.Context, id string) (Run, error)

	// RecordAttemptIntent stores a's attempt ID and base commit before the
	// agent starts. Calling it again with the same a.ID is a no-op that
	// returns nil: the method is idempotent on retry after a crash between
	// the write and the caller observing it succeeded. It returns an error
	// satisfying errors.Is(err, ErrNotFound) if runID does not exist.
	RecordAttemptIntent(ctx context.Context, runID string, a Attempt) error

	// UpdateRunState moves run id from its current state to 'to', keyed to
	// the Run.Version the caller last read with GetRun. It returns
	// *InvalidTransitionError if the move is disallowed, a *ConflictError
	// if version no longer matches the run's current Version (another
	// writer won; exactly one concurrent caller for a given version
	// succeeds, and that caller's write advances the stored run's Version
	// by exactly one), or an error satisfying errors.Is(err, ErrNotFound)
	// if id does not exist.
	//
	// Retrying with the same, original version after a *ConflictError is
	// always safe: it can never apply a second write, because that
	// version will not match the run's current Version again, whether
	// the caller's own earlier call actually landed or a different
	// writer's did. A *ConflictError does not say which of those
	// happened — reread the run with GetRun to find out. Rereading the
	// Version and then repeating the exact same transition is not a safe
	// way to confirm it happened: if the write already landed, the run
	// is now in state 'to', and Decision A disallows a state
	// transitioning to itself, so the repeat returns
	// *InvalidTransitionError (with From == To == 'to') instead of
	// succeeding again. That specific error is itself the signal that
	// the transition already took effect.
	UpdateRunState(ctx context.Context, id string, version int, to RunState) error

	// RecordCheckAttempt stores one check or scenario attempt result.
	// Calling it again with the same Name and Attempt overwrites the prior
	// result rather than duplicating it, so it is idempotent on retry. It
	// returns an error satisfying errors.Is(err, ErrNotFound) if runID
	// does not exist.
	RecordCheckAttempt(ctx context.Context, runID string, c CheckAttempt) error
}

// ConflictError reports that UpdateRunState's version no longer matches the
// run's current version.
type ConflictError struct {
	RunID string
}

// Error returns "core: conflict updating run <id>: version is stale".
func (e *ConflictError) Error() string {
	return "core: conflict updating run " + e.RunID + ": version is stale"
}

// BlobStore stores immutable byte blobs by key, such as transcripts, check
// output and evidence envelopes.
type BlobStore interface {
	// Put writes data under key atomically: a reader never observes a
	// partially written blob, and a crash mid-write leaves the prior
	// content (or nothing) rather than a truncated one. Calling it again
	// with the same key and data is idempotent, overwriting the prior
	// content with the same bytes; Put returns a non-nil error, with the
	// prior content (or nothing) left in place, if data cannot be fully
	// read or fully written.
	Put(ctx context.Context, key string, data io.Reader) error

	// Get returns the content stored under key, or an error satisfying
	// errors.Is(err, ErrNotFound) if key does not exist. The caller must
	// close the returned reader. Get has no side effect, so calling it
	// again for the same key is always safe to retry.
	Get(ctx context.Context, key string) (io.ReadCloser, error)

	// Exists reports whether key has been Put. It has no side effect, so
	// calling it again for the same key is always safe to retry. Exists
	// returns a non-nil error only if the check itself could not be
	// completed (for example, an unreachable storage backend); a missing
	// key is reported as (false, nil), not as an error.
	Exists(ctx context.Context, key string) (bool, error)
}

// Executor runs one pipeline step's external process and streams its
// transcript.
type Executor interface {
	// Run starts input's process and blocks until it exits or ctx is
	// done. There is no separate cancel method: cancelling ctx stops the
	// step's whole process tree, and Run returns once that tree has fully
	// exited, with a StepResult whose Status is StepCancelled and an
	// error that wraps ctx.Err() (so errors.Is(err, context.Canceled) or
	// errors.Is(err, context.DeadlineExceeded) reports true). On a normal
	// exit Run returns a StepResult with Status StepSucceeded or
	// StepFailed and a nil error. An error Run cannot attribute to ctx
	// (for example, it could not start the process at all) is returned
	// unwrapped, with a zero StepResult. Calling Run twice for the same
	// StepInput starts two independent processes: Run itself is not
	// idempotent — idempotency is each step kind's own responsibility
	// (see StepLabels).
	Run(ctx context.Context, input StepInput) (StepResult, error)
}

// StepInput is what an Executor needs to run one step. It never carries a
// model provider credential (security invariant 1).
type StepInput struct {
	Kind       StepKind
	WorkDir    string
	Args       []string
	Transcript io.Writer
}

// StepStatus is the outcome of one Executor.Run call.
type StepStatus string

const (
	StepSucceeded StepStatus = "succeeded"
	StepFailed    StepStatus = "failed"
	StepCancelled StepStatus = "cancelled"
)

// StepResult is what an Executor reports after a step finishes or is
// stopped.
type StepResult struct {
	Status       StepStatus
	InputTokens  int64
	OutputTokens int64
	CachedTokens int64
	CostUSD      float64
}

// Signer signs evidence envelopes with a key the caller never sees in the
// clear.
type Signer interface {
	// KeyID returns the signer's current key ID (the hex SHA-256 of the raw
	// public key) and the raw public key bytes. It does not reveal where
	// or how the private key is stored. KeyID has no side effect, so
	// calling it again is always safe to retry; it returns a non-nil error
	// only if no key is currently available (for example, the signer has
	// not yet been provisioned with one).
	KeyID(ctx context.Context) (keyID string, publicKey []byte, err error)

	// Sign returns a signature over data. Calling it twice with the same
	// data returns two valid, independently verifiable signatures; neither
	// call has an observable side effect, so Sign is always safe to call
	// again after any error. It returns a non-nil error, with a nil
	// signature, only if it could not produce one (for example, no key is
	// currently available).
	Sign(ctx context.Context, data []byte) (signature []byte, err error)
}

// EventSource delivers external events (new issues, new pull-request
// comments) for runs this process owns.
type EventSource interface {
	// Next blocks until an event is available or ctx is done, and returns
	// it along with an opaque delivery token for Ack. An event not yet
	// Acked — including after a restart mid-batch — is redelivered by a
	// later Next call rather than lost; Next never fails by delivering the
	// same event twice without an intervening redelivery, so a caller that
	// crashes before Acking and calls Next again simply receives the same
	// event again. Next returns a non-nil error, with a zero Event and
	// DeliveryToken, only if ctx is done or delivery itself fails.
	Next(ctx context.Context) (Event, DeliveryToken, error)

	// Ack confirms token's event was fully handled, so it is not
	// redelivered. Calling it twice with the same token is a no-op that
	// returns nil, so Ack is idempotent on retry. It returns an error
	// satisfying errors.Is(err, ErrNotFound) if token does not name a
	// delivery this EventSource issued.
	Ack(ctx context.Context, token DeliveryToken) error
}

// Event is one externally observed occurrence an EventSource delivers.
type Event struct {
	Kind string
	Repo string
	ID   string
}

// DeliveryToken identifies one EventSource.Next delivery for Ack.
type DeliveryToken string
