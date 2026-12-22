//go:build linux || darwin

package ownership

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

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
	return r, nil
}

// FenceDrained durably fences a crossed-authorization record given
// independent drain proof. proven must be RecoverAuthorized's own
// record; the current record must still match it, or this refuses.
func FenceDrained(ctx context.Context, dir string, proven Record) (Decision, error) {
	l, err := Acquire(ctx, dir)
	if err != nil {
		return Reconcile, err
	}
	defer func() { _ = l.Close() }()
	r, err := l.Read()
	if err != nil {
		return Reconcile, fmt.Errorf("%w: re-inspect retained evidence for %q: %w", ErrReconciliationRequired, dir, err)
	}
	if r.Phase == Fenced {
		return FencedDecision, nil
	}
	if (r.Phase != RunningPhase && r.Phase != Complete) || !sameLaunch(r, proven) || r.AgentPID != proven.AgentPID {
		return Reconcile, ErrTransition
	}
	r.Phase = Fenced
	if err := l.write(r); err != nil {
		return Reconcile, err
	}
	return FencedDecision, nil
}
