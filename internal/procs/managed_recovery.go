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
// identity, stopping one first if it finds it. A helper that is itself
// still alive is a live leader that may still finish its own cleanup,
// so its survivor is left alone and ReconcileRequired is returned
// without ever sending it a signal. Anything this function cannot
// itself confirm also returns ReconcileRequired, unsent.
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

// stopSurvivingGroup stops whatever of id's group still remains,
// independently re-verified rather than assumed from a persisted record.
// id.PID being dead does not by itself mean id's group is empty: this
// package's agent is always its own group leader (GroupID == PID), but a
// descendant that leader spawned before dying is orphaned, not removed
// -- it keeps the leader's pgid for as long as it runs. StopIdentity is
// tried first, exactly as every other caller in this package already
// uses it, for the case its own re-check actually protects: id.PID still
// alive, possibly under a changed group or a since-reused PID.
// groupIsEmpty is then the single authoritative check for what StopIdentity
// cannot cover -- id.PID already gone -- using stopGroup, the same
// signal-then-confirm-empty primitive StopIdentity itself ultimately
// calls, never new signal logic. This still cannot rule out the one
// residual case no pgid-keyed check in this package can: the OS reusing
// id.PID for an unrelated new group leader within the same restart
// window, a pre-existing limit of signalling by pgid at all (see this
// file's own package doc on a setsid descendant leaving the group), not
// one this function introduces.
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
	if groupIsEmpty(id.GroupID) {
		return nil
	}
	// id.PID was independently confirmed dead above (FindStale/StopIdentity
	// found no live match for it): the signal about to go to id.GroupID is
	// authorized only by that numeric pgid still appearing non-empty, not
	// by any live process this function has verified. Because this
	// package always starts its own group leader with GroupID == PID, the
	// only way the OS can hand that same numeric id to a brand-new,
	// unrelated group is by reusing id.PID itself as a live process's own
	// PID -- so re-checking id.PID immediately before signalling, the
	// same way StopIdentity re-checks immediately before its own signal,
	// is what rules that out. Finding it alive again, for any start time,
	// means the numeric match is no longer proof of ownership: reconcile
	// instead of signalling a stranger's group.
	if _, lookupErr := DefaultLookup(id.PID); lookupErr == nil {
		return fmt.Errorf("%w: pid %d for attempt leader appears reused; refusing to signal group %d", ownership.ErrReconciliationRequired, id.PID, id.GroupID)
	} else if !errors.Is(lookupErr, ErrProcessNotFound) {
		return lookupErr
	}
	return stopGroup(ctx, id.GroupID, StopOptions{})
}
