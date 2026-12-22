//go:build linux || darwin

package procs

import (
	"context"
	"errors"
	"fmt"

	"github.com/onrise-factory/runtime/internal/ownership"
)

// ErrLiveHelper is returned by RecoverManagedAttempt when the attempt's
// dedicated launch parent is still alive. It may still be mid-cleanup on
// its own; its eventual signal and record write must never be duplicated
// or raced by a concurrent restart.
var ErrLiveHelper = errors.New("procs: helper is still alive; its own cleanup must not be duplicated")

// RecoveryDecision is the outcome of independently re-verifying one
// managed attempt's ownership evidence at restart.
type RecoveryDecision int

const (
	// ReconcileRequired means cleanup could not be independently proved.
	// No signal was sent to anything.
	ReconcileRequired RecoveryDecision = iota
	// ReplaySafe means no live process still matches this attempt's
	// recorded agent identity -- verified directly, never assumed from
	// the record's Phase alone -- so replay may proceed.
	ReplaySafe
)

// RecoverManagedAttempt independently re-verifies one managed attempt's
// ownership evidence at restart. A persisted Phase, even Complete, is
// never trusted as proof by itself: ReplaySafe is returned only once
// this package's own liveness check -- the same PID-plus-start-time
// match FindStale and StopIdentity already require everywhere else --
// has confirmed no live process still matches the recorded agent
// identity. A helper, or the agent leader itself, independently found
// still alive is a live leader that may still finish its own cleanup, so
// it is left alone and ReconcileRequired is returned without ever
// sending it a signal: no check-then-kill is ever used here. Anything
// this function cannot itself confirm also returns ReconcileRequired,
// unsent.
func RecoverManagedAttempt(ctx context.Context, dir string) (RecoveryDecision, error) {
	if decision, err := ownership.Recover(ctx, dir); err == nil {
		if decision == ownership.FencedDecision {
			return ReplaySafe, nil
		}
	} else if !errors.Is(err, ownership.ErrReconciliationRequired) {
		return ReconcileRequired, err
	}

	lock, err := ownership.Acquire(ctx, dir)
	if err != nil {
		return ReconcileRequired, err
	}
	defer func() { _ = lock.Close() }()
	record, err := lock.Read()
	if err != nil {
		return ReconcileRequired, err
	}

	if live, lookupErr := DefaultLookup(record.HelperPID); lookupErr == nil {
		if live.StartTime == record.HelperStart {
			return ReconcileRequired, fmt.Errorf("%w: helper %d for attempt %q", ErrLiveHelper, record.HelperPID, record.Attempt)
		}
	} else if !errors.Is(lookupErr, ErrProcessNotFound) {
		return ReconcileRequired, lookupErr
	}

	if record.AgentPID == 0 {
		return ReconcileRequired, fmt.Errorf("%w: attempt %q never recorded an agent", ownership.ErrReconciliationRequired, record.Attempt)
	}

	id := Identity{PID: record.AgentPID, StartTime: record.AgentStart, GroupID: record.AgentPID}
	if err := reconcileSurvivingGroup(id); err != nil {
		return ReconcileRequired, err
	}

	if record.Phase == ownership.RunningPhase {
		_ = lock.Complete(record)
	}
	return ReplaySafe, nil
}

// reconcileSurvivingGroup never signals anything. A surviving leader
// independently confirmed alive is preserved exactly like a live helper
// above -- re-checking PID, start time and GroupID immediately before a
// signal still only ties that check to a bare numeric group, never to the
// signal itself, so no check-then-kill is safe here either. Only once the
// leader itself is independently confirmed dead does this check whether
// its group has already emptied on its own; see errDeadLeaderGroup below
// for why no numeric fallback replaces that either.
func reconcileSurvivingGroup(id Identity) error {
	if live, err := DefaultLookup(id.PID); err == nil {
		if live.StartTime == id.StartTime {
			return fmt.Errorf("%w: agent leader %d is still alive", ErrLiveHelper, id.PID)
		}
	} else if !errors.Is(err, ErrProcessNotFound) {
		return err
	}
	if groupIsEmpty(id.GroupID) {
		return nil
	}
	return errDeadLeaderGroup(id)
}

// errDeadLeaderGroup reports that id's leader is confirmed dead but its
// group is not empty, with no stable way left to prove who those members
// now are. A live-or-dead recheck of id.PID, however close to a signal,
// can never settle it: the OS can have handed id.PID to an unrelated
// process that became a new, same-numbered group leader and *itself*
// already exited too, leaving that stranger's own children -- never this
// attempt's -- as the only thing a numeric pgid probe can find at this
// exact number. No PID or PGID check distinguishes that from the
// harmless case where nothing was ever reused. Proving it needs authority
// that survives independent of any such number -- a dedicated cgroup per
// launch (membership fixed regardless of PID reuse), or the dedicated
// helper retaining a pidfd across its own exit -- and this package has
// neither: the helper is itself already confirmed dead by the time
// RecoverManagedAttempt ever reaches this call (its own ErrLiveHelper
// check above refuses to run at all while the helper is alive). Until one
// exists, fail closed rather than risk signalling a stranger's group.
func errDeadLeaderGroup(id Identity) error {
	return fmt.Errorf("%w: attempt leader %d is dead and group %d cannot be attributed without PID/PGID reuse risk; no stable authority to signal it", ownership.ErrReconciliationRequired, id.PID, id.GroupID)
}
