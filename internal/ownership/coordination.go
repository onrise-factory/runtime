//go:build linux || darwin

package ownership

import (
	"context"
	"errors"
	"fmt"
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
// attempt. A record, including a fenced one, is never silently replaced.
func Reserve(ctx context.Context, dir string, r Record) error {
	l, err := Acquire(ctx, dir)
	if err != nil {
		return err
	}
	defer func() { _ = l.Close() }()
	r.Phase = Reserved
	return l.begin(r)
}

// Launch is the only authorization path for a reserved attempt. The stable
// lock spans the durable launch transition, spawn callback and registration.
// If the callback or registration fails, launching evidence remains and
// recovery must reconcile. Callers must retain the spawned child's handle.
// spawn returns the agent's own start time together with its PID, in the
// one atomic write that also records AgentPID: a restart can then
// independently re-verify this exact process by PID and start time
// together, never by a possibly-reused PID alone.
func Launch(ctx context.Context, dir string, permit Record, spawn func() (pid int, startTime int64, err error)) error {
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
	pid, startTime, err := spawn()
	if err != nil {
		return err
	}
	if pid <= 0 {
		return fmt.Errorf("ownership: invalid spawned PID")
	}
	if startTime == 0 {
		return fmt.Errorf("ownership: invalid spawned start time")
	}
	r.AgentPID = pid
	r.AgentStart = startTime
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
