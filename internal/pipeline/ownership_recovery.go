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
// cross authorization -- Launching, running or complete -- is escalated
// through procs.VerifyLaunchReplaySafe to a real, kernel-verified
// drain-proof query against the exact helper that launch's own record
// names (ownership.FenceDrained, via internal/drainpeer): only a live
// reply naming that exact identity as genuinely drained ever reports
// safe for a crossed-authorization launch. Anything short of that --
// no reply, an unverifiable peer, a still-live agent, or drain proof
// genuinely unavailable (Darwin's pinned filesystem-path limitation) --
// fails closed, (false, nil): never a guess, never a signal. This is
// the same procs.VerifyLaunchReplaySafe internal/engine.Engine.Recover
// uses; this package never reimplements that decision itself.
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
// procs.VerifyLaunchReplaySafe durably fences a never-launched record
// exactly as ownership.Recover alone did, and now also resolves a
// record that crossed authorization via a real kernel-verified
// drain-proof query (ownership.FenceDrained) before ever reporting it
// safe. Any error it returns -- a malformed record, one still
// unresolved after drain proof, or this call's own inability to
// acquire the lock at all (exactly what a live leader holding that
// same lock looks like, within Acquire's own bounded wait) -- is
// treated the same way: not safe, and not propagated as a fatal error,
// since the caller's own response to "not safe" is to park the run at
// needs_reconcile rather than guess. See ownershipReplaySafe's doc for
// why a live or unverifiable agent is never signalled here.
func reconcileLaunch(ctx context.Context, launchDir string) (bool, error) {
	decision, err := procs.VerifyLaunchReplaySafe(ctx, launchDir)
	if err != nil {
		return false, nil
	}
	return decision == ownership.FencedDecision, nil
}
