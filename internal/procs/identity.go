package procs

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"syscall"
)

// ErrProcessNotFound is returned by a ProcessLookup when pid does not
// currently exist.
var ErrProcessNotFound = errors.New("procs: process not found")

// ErrStaleIdentity is returned by StopIdentity when, immediately before
// signalling, id's process is no longer alive or no longer matches the
// recorded start time — e.g. its PID has been reused by an unrelated
// process since FindStale last saw it. Nothing is signalled in that case.
var ErrStaleIdentity = errors.New("procs: identity no longer matches a live process")

// ProcessLookup reads a live process's current Identity, for injection in
// tests instead of the real process table.
type ProcessLookup func(pid int) (Identity, error)

// DefaultLookup reads the real process table (/proc on Linux, sysctl on
// macOS).
var DefaultLookup ProcessLookup = defaultLookup

func defaultLookup(pid int) (Identity, error) {
	if processMissing(pid) {
		return Identity{}, ErrProcessNotFound
	}
	startTime, err := readStartTime(pid)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
			return Identity{}, ErrProcessNotFound
		}
		return Identity{}, err
	}

	zombie, err := isZombie(pid)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
			return Identity{}, ErrProcessNotFound
		}
		return Identity{}, err
	}
	if zombie {
		return Identity{}, ErrProcessNotFound
	}

	groupID, err := processGroupID(pid)
	if err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return Identity{}, ErrProcessNotFound
		}
		return Identity{}, err
	}

	return Identity{PID: pid, StartTime: startTime, GroupID: groupID}, nil
}

// SaveIdentities writes ids as one JSON array to w.
func SaveIdentities(w io.Writer, ids []Identity) error {
	return json.NewEncoder(w).Encode(ids)
}

// LoadIdentities reads a JSON array of Identity written by SaveIdentities.
func LoadIdentities(r io.Reader) ([]Identity, error) {
	var ids []Identity
	if err := json.NewDecoder(r).Decode(&ids); err != nil {
		return nil, err
	}
	return ids, nil
}

// FindStale returns the subset of ids whose process is still alive and
// whose live start time still matches the recorded one — candidates for
// StopIdentity. An id whose PID now belongs to a different process (start
// time differs) or whose PID is gone is excluded, never signalled.
func FindStale(ids []Identity, lookup ProcessLookup) ([]Identity, error) {
	var stale []Identity
	for _, id := range ids {
		live, err := lookup(id.PID)
		if errors.Is(err, ErrProcessNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if live.StartTime == id.StartTime {
			stale = append(stale, id)
		}
	}
	return stale, nil
}

// StopIdentity signals the group named by id (found via FindStale, e.g.
// after a restart with no live Handle) the same way Handle.Stop does. It
// first refuses a group id that is never safe to signal (ErrUnsafeGroup:
// see validateGroupID), independent of whether id's process is even still
// alive. It then re-checks, via DefaultLookup, that id's process is still
// alive, with a matching start time, and still leads that same group,
// immediately before signalling anything: this closes the window between
// an earlier FindStale call and this one, and catches a process that has
// since changed its own group — this package only ever starts a process
// as the leader of its own group, so a live process no longer leading the
// recorded group is as much a mismatch as a reused PID. It returns
// ErrStaleIdentity, without signalling, if any of the liveness checks
// fails.
func StopIdentity(ctx context.Context, id Identity, opts StopOptions) error {
	if err := validateGroupID(id.GroupID); err != nil {
		return err
	}

	live, err := DefaultLookup(id.PID)
	if errors.Is(err, ErrProcessNotFound) {
		return ErrStaleIdentity
	}
	if err != nil {
		return err
	}
	if live.StartTime != id.StartTime {
		return ErrStaleIdentity
	}
	if live.GroupID != id.GroupID {
		return ErrStaleIdentity
	}
	return stopGroup(ctx, id.GroupID, opts)
}
