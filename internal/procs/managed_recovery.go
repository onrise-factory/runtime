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
// cleanup, per Factory #100's own Gate 2 decision -- so ReplaySafe is
// returned only once this package's own liveness check -- the same
// PID-plus-start-time match FindStale and StopIdentity already require
// everywhere else -- has confirmed no live process still matches the
// recorded agent identity, stopping one first if it finds it. A helper
// that is itself still alive is a live leader that may still finish its
// own cleanup, so its survivor is left alone and ReconcileRequired is
// returned without ever sending it a signal. Anything this function
// cannot itself confirm also returns ReconcileRequired, unsent.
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
	if err := stopSurvivingGroup(ctx, id); err != nil {
		return ReconcileRequired, err
	}

	if record.Phase == ownership.RunningPhase {
		_ = lock.Complete(record)
	}
	return ReplaySafe, nil
}

// stopSurvivingGroup stops id's group only while id.PID itself is still
// verified alive: FindStale finds it, then StopIdentity re-checks PID,
// start time and GroupID together immediately before signalling -- the
// exact live process this package started, never a guess. Once id.PID is
// confirmed dead, this never sends id.GroupID a signal of its own: see
// verifyGroupHasNoSurvivor below for how it is independently settled
// instead, and errDeadLeaderGroup for why no numeric liveness guess may
// ever stand in for that.
func stopSurvivingGroup(ctx context.Context, id Identity) error {
	stale, err := FindStale([]Identity{id}, DefaultLookup)
	if err != nil {
		return err
	}
	if len(stale) > 0 {
		if err := StopIdentity(ctx, id, StopOptions{}); err != nil && !errors.Is(err, ErrStaleIdentity) {
			return err
		}
	}
	if verifyGroupHasNoSurvivor(id.GroupID) {
		return nil
	}
	return errDeadLeaderGroup(id)
}

// verifyGroupHasNoSurvivor independently settles, without ever sending
// id.GroupID a signal of its own, whether anything in it is currently
// alive. groupIsEmpty alone is not enough: it also reports "not empty"
// for a group holding only zombies this package's own helper, or
// another ancestor, has not yet been scheduled to reap, which a
// just-finished, genuinely verified cleanup leaves behind for an
// indeterminate but normally brief moment -- a real, scheduling-only
// gap, never proof that anything is actually still running.
// groupMembersAllZombieOrGone scans every process in /proc directly by
// its current state, settling that gap the same way Stop's own
// post-signal confirmation does, but here with no signal of ours
// involved at all: every member genuinely alive (state neither Z nor
// X) correctly still refuses, including an unrelated process that has
// only coincidentally reused this exact pgid number -- that one is
// still live and this never signals it, so nothing is misattributed
// either way. Ambiguous evidence (ok == false: an unreadable /proc
// entry, or Darwin, where no such scan exists) is never treated as
// safe.
func verifyGroupHasNoSurvivor(pgid int) bool {
	if groupIsEmpty(pgid) {
		return true
	}
	allZombie, ok := groupMembersAllZombieOrGone(pgid)
	return ok && allZombie
}

// errDeadLeaderGroup reports that id's leader is confirmed dead but
// verifyGroupHasNoSurvivor could not independently settle that nothing
// in its group is still alive, with no stable way left to prove who
// those members now are. A live-or-dead recheck of id.PID, however
// close to a signal, can never settle it on its own: the OS can have
// handed id.PID to an unrelated process that became a new, same-
// numbered group leader and is itself still running. No PID or PGID
// check distinguishes that from the harmless case where nothing was
// ever reused; verifyGroupHasNoSurvivor's direct, unsignalled state
// scan is what actually tells them apart, and this is reached only when
// even that could not settle it. Until a stronger authority exists --
// a dedicated cgroup per launch (membership fixed regardless of PID
// reuse), or the dedicated helper retaining a pidfd across its own exit
// -- fail closed rather than risk signalling a stranger's group.
func errDeadLeaderGroup(id Identity) error {
	return fmt.Errorf("%w: attempt leader %d is dead and group %d cannot be attributed without PID/PGID reuse risk; no stable authority to signal it", ownership.ErrReconciliationRequired, id.PID, id.GroupID)
}
