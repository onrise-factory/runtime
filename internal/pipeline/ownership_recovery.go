package pipeline

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/onrise-factory/runtime/internal/ownership"
	"github.com/onrise-factory/runtime/internal/procs"
)

// ownershipReplaySafe inspects attemptID's own durable launch evidence --
// written by the real fenced host launch (executor.Select level 0),
// never by this package -- and reports whether its interrupted step may
// be reset and replayed. An attempt with no launch evidence at all
// reports (true, nil): nothing here changes that attempt's existing,
// unchanged StepLabel-driven decision (the legacy/unfenced path, or a
// managed attempt that crashed before its step ever reached a real
// launch).
//
// A launch whose own record proves it never crossed authorization
// (ownership.Recover's FencedDecision, covering both an already-fenced
// record and a Reserved one it fences on the spot) is safe. One that did
// cross it is safe only when its recorded leader is independently
// verified dead by procs.FindStale; a live or unverifiable leader --
// including lock contention this call cannot resolve -- fails closed:
// (false, nil), never a guess, never a signal. A verified-dead leader's
// surviving process-group members are stopped here, under the same
// conservative StopIdentity path the legacy identities.json sweep
// already uses, before the caller ever resets or replays.
func ownershipReplaySafe(ctx context.Context, home, attemptID string) (bool, error) {
	dir := filepath.Join(ownership.AttemptDir(home, attemptID), ownership.LaunchesSubdir)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		safe, err := reconcileLaunch(ctx, filepath.Join(dir, entry.Name()))
		if err != nil {
			return false, err
		}
		if !safe {
			return false, nil
		}
	}
	return true, nil
}

// reconcileLaunch decides one launch directory's own replay safety.
// ownership.Recover already durably fences a never-launched record and
// reports that decision; any error it returns -- a malformed record, one
// whose phase proves the launch crossed authorization, or this call's own
// inability to acquire the lock at all -- falls through to an
// independent liveness check instead of being treated as fatal, since a
// live leader holding that same lock is exactly what a bounded Acquire
// timeout there looks like.
func reconcileLaunch(ctx context.Context, launchDir string) (bool, error) {
	decision, err := ownership.Recover(ctx, launchDir)
	if err == nil {
		return decision == ownership.FencedDecision, nil
	}
	return verifiedDeadLeader(ctx, launchDir)
}

// verifiedDeadLeader reports true only when the launch's own dedicated
// parent helper -- HelperPID/HelperStart, the one process fenced.go's
// runFenced makes responsible for the agent child's whole lifecycle,
// including reaping it -- is independently confirmed dead by a fresh
// procs.DefaultLookup (gone, or its PID reused by an unrelated process).
// A live or unverifiable helper, or any failure to acquire the lock or
// read the record, reports (false, nil): unproven, never a signal. Once
// the helper is confirmed dead, it can no longer be trusted to have
// reaped its own agent, so any surviving member of the agent's own
// process group (Setpgid'd to AgentPID at launch) is stopped, under the
// same conservative StopIdentity path the legacy identities.json sweep
// already uses; Record carries no start time for AgentPID itself, so
// that identity is looked up fresh, exactly as this launch's own K2/K3
// proof harness already verifies leader exit.
func verifiedDeadLeader(ctx context.Context, launchDir string) (bool, error) {
	lock, err := ownership.Acquire(ctx, launchDir)
	if err != nil {
		return false, nil
	}
	defer func() { _ = lock.Close() }()
	record, err := lock.Read()
	if err != nil {
		return false, nil
	}
	if live, lookupErr := procs.DefaultLookup(record.HelperPID); lookupErr == nil {
		if live.StartTime == record.HelperStart {
			return false, nil
		}
	} else if !errors.Is(lookupErr, procs.ErrProcessNotFound) {
		return false, nil
	}
	if record.AgentPID <= 0 {
		return true, nil
	}
	live, lookupErr := procs.DefaultLookup(record.AgentPID)
	if errors.Is(lookupErr, procs.ErrProcessNotFound) {
		return true, nil
	}
	if lookupErr != nil {
		return false, lookupErr
	}
	id := procs.Identity{PID: record.AgentPID, StartTime: live.StartTime, GroupID: record.AgentPID}
	if err := procs.StopIdentity(ctx, id, procs.StopOptions{}); err != nil && !errors.Is(err, procs.ErrStaleIdentity) {
		return false, err
	}
	return true, nil
}
