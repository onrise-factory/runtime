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
// never trusted as proof by itself -- a writable record cannot prove
// cleanup, per Factory #100's own Gate 2 decision. ReplaySafe is
// returned only once no live process still matches the recorded agent
// identity. A helper, or the agent leader itself, found alive is left
// alone (no check-then-kill): ReconcileRequired is returned unsent,
// also for anything this function cannot itself confirm.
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

// reconcileSurvivingGroup never signals anything: a live leader is
// preserved like a live helper, no check-then-kill. Only once it is
// confirmed dead does this check whether its group already emptied,
// via the plain, unsignalled groupIsEmpty probe -- never a /proc scan
// standing in as proof: a scan enumerates at one instant and cannot see
// a fork that lands after it reads, nor any member hidden from it (a
// different mount or PID namespace, an unreadable entry), so it can
// only ever be additional ambiguity, never certainty, about a group
// this process never itself signalled. A nonempty or ambiguous result
// here always reconciles; see errDeadLeaderGroup for why no numeric
// liveness guess may ever stand in for real, independent proof.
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
// group is not empty, with no stable way left to prove who those
// members now are -- including a group holding only a genuinely dead
// descendant still awaiting reap, which this deliberately cannot tell
// apart from one truly still running. A live-or-dead recheck of
// id.PID, however close to a signal, can never settle it either: the
// OS can have handed id.PID to an unrelated process that became a new,
// same-numbered group leader and is itself still running. No PID or
// PGID check, and no scan of this process's own, distinguishes any of
// that from the harmless case where nothing was ever reused. Until a
// stronger authority exists -- a dedicated cgroup per launch
// (membership fixed regardless of PID reuse), or the dedicated helper
// retaining a pidfd across its own exit -- fail closed rather than
// risk signalling a stranger's group.
func errDeadLeaderGroup(id Identity) error {
	return fmt.Errorf("%w: attempt leader %d is dead and group %d cannot be attributed without PID/PGID reuse risk; no stable authority to signal it", ownership.ErrReconciliationRequired, id.PID, id.GroupID)
}
