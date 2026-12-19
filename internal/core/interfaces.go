package core

import (
	"context"
	"io"
)

// Store persists runs, attempts and check results with transactional and
// optimistic-concurrency guarantees.
type Store interface {
	// WithTx runs fn in a transaction. If fn returns an error, every write
	// fn made is rolled back and WithTx returns that error unchanged;
	// otherwise all of fn's writes commit together. fn must not retain tx
	// beyond the call.
	WithTx(ctx context.Context, fn func(tx StoreTx) error) error
}

// StoreTx is the set of writes and reads available inside a Store
// transaction.
type StoreTx interface {
	// CreateRun creates a new run in RunQueued. Calling it twice with the
	// same run ID is not idempotent: the second call returns an error.
	CreateRun(ctx context.Context, run Run) error

	// GetRun returns the run with the given ID, or an error if it does not
	// exist.
	GetRun(ctx context.Context, id string) (Run, error)

	// RecordAttemptIntent stores a's attempt ID and base commit before the
	// agent starts. Calling it again with the same a.ID is a no-op: the
	// method is idempotent on retry after a crash between the write and the
	// caller observing it succeeded.
	RecordAttemptIntent(ctx context.Context, runID string, a Attempt) error

	// UpdateRunState moves run id from its current state to 'to', keyed to
	// the version the caller last read. It returns *InvalidTransitionError
	// if the move is disallowed, or a *ConflictError if version no longer
	// matches the run's current version (another writer won); exactly one
	// concurrent caller for the same version succeeds.
	UpdateRunState(ctx context.Context, id string, version int, to RunState) error

	// RecordCheckAttempt stores one check or scenario attempt result.
	// Calling it again with the same Name and Attempt overwrites the prior
	// result rather than duplicating it.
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
	// with the same key overwrites the prior content.
	Put(ctx context.Context, key string, data io.Reader) error

	// Get returns the content stored under key, or an error if key does
	// not exist. The caller must close the returned reader.
	Get(ctx context.Context, key string) (io.ReadCloser, error)

	// Exists reports whether key has been Put.
	Exists(ctx context.Context, key string) (bool, error)
}

// Executor runs one pipeline step's external process and streams its
// transcript.
type Executor interface {
	// Run starts step's process and blocks until it exits, is cancelled via
	// ctx, or the returned Result's Status says otherwise. Calling Run
	// twice for the same StepInput starts two independent processes: Run
	// itself is not idempotent — idempotency is each step kind's own
	// responsibility (see StepLabels).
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
	// or how the private key is stored.
	KeyID(ctx context.Context) (keyID string, publicKey []byte, err error)

	// Sign returns a signature over data. Calling it twice with the same
	// data returns two valid, independently verifiable signatures; neither
	// call has an observable side effect to retry.
	Sign(ctx context.Context, data []byte) (signature []byte, err error)
}

// EventSource delivers external events (new issues, new pull-request
// comments) for runs this process owns.
type EventSource interface {
	// Next blocks until an event is available or ctx is done, and returns
	// it along with an opaque delivery token for Ack. An event not yet
	// Acked — including after a restart mid-batch — is redelivered by a
	// later Next call rather than lost; Next never fails by delivering the
	// same event twice without an intervening redelivery.
	Next(ctx context.Context) (Event, DeliveryToken, error)

	// Ack confirms token's event was fully handled, so it is not
	// redelivered. Calling it twice with the same token is a no-op.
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
