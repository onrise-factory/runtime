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
// (procs.VerifyLaunchReplaySafe's FencedDecision, covering an
// already-fenced record and a Reserved one it fences on the spot) is
// safe. One that did cross authorization -- Launching, running or
// complete -- is safe only when that same call also obtained
// independent drain proof (procs.RequestDrainProof, verified against
// the exact helper and agent identity the record names) that the
// agent and its full group already finished draining; otherwise it
// fails closed, (false, nil): never a guess, never a signal. A crash
// between ownership.Launch's spawn callback returning a PID and that
// PID being durably written can leave a live agent with no persisted
// identity to query drain proof about at all (Phase Launching,
// AgentPID still 0); resetting or signalling on a guess there is
// exactly the unsafe shortcut this package refuses to take, and
// remains the one gap procs.VerifyLaunchReplaySafe does not close
// (the K2 I5 gap).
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
// procs.VerifyLaunchReplaySafe already durably fences a never-launched
// record, and independently verifies drain proof for one that crossed
// authorization, reporting that decision; any error it returns -- a
// malformed record, one still unproven even after seeking drain proof,
// or this call's own inability to acquire the lock at all (exactly what
// a live leader holding that same lock looks like, within Acquire's own
// bounded wait) -- is treated the same way: not safe, and not
// propagated as a fatal error, since the caller's own response to "not
// safe" is to park the run at needs_reconcile rather than guess. This
// package itself never signals a process or resets a worktree on the
// strength of this call alone; see ownershipReplaySafe's doc for the
// one gap drain proof cannot close.
func reconcileLaunch(ctx context.Context, launchDir string) (bool, error) {
	decision, err := procs.VerifyLaunchReplaySafe(ctx, launchDir)
	if err != nil {
		return false, nil
	}
	return decision == ownership.FencedDecision, nil
}
