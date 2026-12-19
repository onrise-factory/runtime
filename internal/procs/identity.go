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

// ProcessLookup reads a live process's current Identity, for injection in
// tests instead of the real process table.
type ProcessLookup func(pid int) (Identity, error)

// DefaultLookup reads the real process table (/proc on Linux, sysctl on
// macOS).
var DefaultLookup ProcessLookup = defaultLookup

func defaultLookup(pid int) (Identity, error) {
	startTime, err := readStartTime(pid)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
			return Identity{}, ErrProcessNotFound
		}
		return Identity{}, err
	}
	return Identity{PID: pid, StartTime: startTime, GroupID: pid}, nil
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
// after a restart with no live Handle) the same way Handle.Stop does.
func StopIdentity(ctx context.Context, id Identity, opts StopOptions) error {
	return stopGroup(ctx, id.GroupID, opts)
}
