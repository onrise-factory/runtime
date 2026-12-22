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
// written by the real fenced host launch (host.WithFencedHome, an
// explicit opt-in Executor option; not yet the default anywhere this
// package or executor.Select calls it), never by this package -- and
// reports whether that one attempt's interrupted step may be reset and
// replayed. An attempt with no launch evidence at all reports (true,
// nil): nothing here changes that attempt's existing, unchanged
// StepLabel-driven decision (the legacy/unfenced path, or a managed
// attempt that crashed before its step ever reached a real launch). The
// caller (recovery.go's Recover) calls this for every attempt the run
// has, current or earlier, and requires every one of them safe: an
// earlier attempt's own still-live or unverifiable launch evidence
// blocks replay just as the current attempt's own would.
//
// A launch whose own record proves it never crossed authorization
// (ownership.Recover's FencedDecision, covering both an already-fenced
// record and a Reserved one it fences on the spot) is safe. One that did
// cross it is safe only when verifiedDeadLeader's own, narrower proof
// holds (see its doc): a live or unverifiable helper, or any launch that
// actually produced a running agent, fails closed -- (false, nil), never
// a guess, never a signal.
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
// procs.DefaultLookup (gone, or its PID reused by an unrelated process),
// AND the record proves no agent was ever actually spawned (AgentPID <=
// 0: the launch durably recorded Launching, but ownership.Launch's own
// spawn callback never returned a PID, e.g. the exec itself failed). A
// live or unverifiable helper, or any failure to acquire the lock or
// read the record, reports (false, nil): unproven, never a signal.
//
// Once a real AgentPID was recorded, this function never signals it
// and reports (false, nil) regardless of how long the helper has been
// dead: Record carries no start time for the agent itself, so the only
// way to act on AgentPID here would be a fresh procs.DefaultLookup at
// that PID -- which describes whatever process currently occupies it,
// not provably the agent this launch spawned. A prior revision of this
// function built a procs.Identity out of that fresh lookup and asked
// procs.StopIdentity to stop it, which can kill an unrelated process
// group that happens to have reused the PID. This never does that: an
// agent-launched record is this package's own "safe fenced retry only
// when proven never launched" boundary, deliberately short of proving
// cleanup for a detached descendant that outlived its own process
// group (the known K2 I5 gap) -- that requires persisting the agent's
// own original identity, not guessing it, and is tracked separately.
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
	return record.AgentPID <= 0, nil
}
