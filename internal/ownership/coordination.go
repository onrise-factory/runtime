//go:build linux || darwin

package ownership

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
)

// Decision is a replay gate, not a cleanup certificate. Reconcile means
// preserve the record and seek independent proof before any replay or signal.
type Decision uint8

// ErrReconciliationRequired means cleanup has not been independently proved.
// The caller must retain the attempt and obtain trustworthy cleanup evidence.
var ErrReconciliationRequired = errors.New("ownership: reconciliation required before replay")

const (
	Reconcile Decision = iota
	FencedDecision
)

// Reserve records intent before the trusted helper reaches its launch point.
// The caller supplies a unique generation and unpredictable nonce for this
// attempt. A record whose launch ever crossed authorization -- Launching,
// running or complete -- is never silently replaced: begin's own ENOENT
// requirement still refuses those. The one exception is a record this same
// directory's Recover already fenced (Decision FencedDecision, Phase
// Fenced): that phase is itself the durable, independently-written proof
// that the retried stage never ran, so a fresh reservation may supersede
// it -- never by deleting the old record, only by atomically overwriting it
// with the new one, same as every other write here.
func Reserve(ctx context.Context, dir string, r Record) error {
	l, err := Acquire(ctx, dir)
	if err != nil {
		return err
	}
	defer func() { _ = l.Close() }()
	r.Phase = Reserved
	existing, readErr := l.Read()
	if readErr != nil {
		if !errors.Is(readErr, unix.ENOENT) {
			return readErr
		}
		return l.begin(r)
	}
	if existing.Phase != Fenced {
		return ErrTransition
	}
	if !valid(r) || r.Attempt != filepath.Base(l.dir) {
		return ErrTransition
	}
	return l.write(r)
}

// Launch is the only authorization path for a reserved attempt. The stable
// lock spans the durable launch transition, spawn callback and registration.
// If the callback or registration fails, launching evidence remains and
// recovery must reconcile. Callers must retain the spawned child's handle.
func Launch(ctx context.Context, dir string, permit Record, spawn func() (int, error)) error {
	l, err := Acquire(ctx, dir)
	if err != nil {
		return err
	}
	defer func() { _ = l.Close() }()
	r, err := l.Read()
	if err != nil {
		return err
	}
	if r.Phase != Reserved || !sameLaunch(r, permit) {
		return ErrTransition
	}
	r.Phase = Launching
	if err := l.write(r); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	pid, err := spawn()
	if err != nil {
		return err
	}
	if pid <= 0 {
		return fmt.Errorf("ownership: invalid spawned PID")
	}
	r.AgentPID = pid
	return l.Running(r)
}

// Recover fences only an attempt that never crossed launch authorization.
// A missing, malformed, launching, running or complete record cannot prove
// cleanup. Lock contention returns Reconcile with the bounded acquire error.
func Recover(ctx context.Context, dir string) (Decision, error) {
	l, err := Acquire(ctx, dir)
	if err != nil {
		return Reconcile, err
	}
	defer func() { _ = l.Close() }()
	r, err := l.Read()
	if err != nil {
		return Reconcile, fmt.Errorf("%w: inspect retained evidence for %q: %w", ErrReconciliationRequired, dir, err)
	}
	if r.Phase == Fenced {
		return FencedDecision, nil
	}
	if r.Phase != Reserved {
		return Reconcile, fmt.Errorf("%w: attempt %q is %s; verify helper cleanup and descendants before replay", ErrReconciliationRequired, r.Attempt, r.Phase)
	}
	r.Phase = Fenced
	if err := l.write(r); err != nil {
		return Reconcile, err
	}
	return FencedDecision, nil
}

// RecoverAuthorized reports the record Recover refused to fence for
// crossing authorization: evidence for FenceDrained. Returns
// ErrTransition for any phase Recover already handles itself.
// DrainSecret is never returned: it is the one value this Record alone
// can never supply to FenceDrained, since only the live helper named by
// this same identity -- queried for real, not merely read back here --
// ever learns it, over its own launch pipe.
func RecoverAuthorized(ctx context.Context, dir string) (Record, error) {
	l, err := Acquire(ctx, dir)
	if err != nil {
		return Record{}, err
	}
	defer func() { _ = l.Close() }()
	r, err := l.Read()
	if err != nil {
		return Record{}, err
	}
	if r.Phase != Launching && r.Phase != RunningPhase && r.Phase != Complete {
		return Record{}, ErrTransition
	}
	r.DrainSecret = ""
	return r, nil
}

// DrainProof is independent evidence that one exact launch's agent was
// durably confirmed drained by the live helper itself -- never a Record
// a caller merely read back via RecoverAuthorized, which asserts
// nothing about drainage at all and never returns DrainSecret. Its
// fields are unexported: the only way to obtain one is NewDrainProof,
// which binds it to this launch's full identity, secret, outcome and
// exit time -- none of which RecoverAuthorized's Record alone supplies.
type DrainProof struct {
	attempt     string
	generation  uint64
	nonce       string
	helperPID   int
	helperStart int64
	agentPID    int
	secret      string
	outcome     string
	exitAt      time.Time
}

// NewDrainProof binds proof to the exact launch identity RecoverAuthorized
// named plus secret, outcome and exit time as the live helper itself
// reported them. All three must be non-empty/non-zero: a caller who
// merely echoes RecoverAuthorized's Record back has none of them, since
// that Record carries no drain outcome, exit time, or secret at all.
func NewDrainProof(attempt string, generation uint64, nonce string, helperPID int, helperStart int64, agentPID int, secret, outcome string, exitAt time.Time) (DrainProof, error) {
	if attempt == "" || generation == 0 || nonce == "" || helperPID <= 0 || helperStart == 0 || agentPID <= 0 {
		return DrainProof{}, ErrTransition
	}
	if secret == "" || outcome == "" || exitAt.IsZero() {
		return DrainProof{}, errors.New("ownership: drain proof requires an authenticated secret, reported outcome and exit time")
	}
	return DrainProof{attempt: attempt, generation: generation, nonce: nonce, helperPID: helperPID, helperStart: helperStart, agentPID: agentPID, secret: secret, outcome: outcome, exitAt: exitAt}, nil
}

// afterFenceDrainedMatch runs, if set, right after FenceDrained confirms
// the current record matches proof and before its final ctx.Err() check
// -- a test-only hook to cancel ctx at exactly that point deterministically.
var afterFenceDrainedMatch func()

// FenceDrained durably fences a crossed-authorization record given
// independent drain proof for this exact launch identity. Even an
// already-fenced row is checked against proof first, so a concurrent
// different launch's fence (Reserve may supersede a Fenced record, see
// Reserve) can never be mistaken for this proof's own success. ctx is
// checked again after the lock, immediately before the only write:
// cancellation there -- including between RequestDrainProof's return
// and this commit -- reports Reconcile, never a replay-eligible fence.
func FenceDrained(ctx context.Context, dir string, proof DrainProof) (Decision, error) {
	l, err := Acquire(ctx, dir)
	if err != nil {
		return Reconcile, err
	}
	defer func() { _ = l.Close() }()
	r, err := l.Read()
	if err != nil {
		return Reconcile, fmt.Errorf("%w: re-inspect retained evidence for %q: %w", ErrReconciliationRequired, dir, err)
	}
	same := r.Attempt == proof.attempt && r.Generation == proof.generation && r.Nonce == proof.nonce &&
		r.HelperPID == proof.helperPID && r.HelperStart == proof.helperStart && r.AgentPID == proof.agentPID &&
		r.DrainSecret == proof.secret
	if r.Phase == Fenced {
		if !same {
			return Reconcile, ErrTransition
		}
		return FencedDecision, nil
	}
	if (r.Phase != RunningPhase && r.Phase != Complete) || !same {
		return Reconcile, ErrTransition
	}
	if afterFenceDrainedMatch != nil {
		afterFenceDrainedMatch()
	}
	if err := ctx.Err(); err != nil {
		return Reconcile, err
	}
	r.Phase = Fenced
	if err := l.write(r); err != nil {
		return Reconcile, err
	}
	return FencedDecision, nil
}
