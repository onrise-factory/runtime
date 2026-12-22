package pipeline

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/onrise-factory/runtime/internal/csfs"
	"github.com/onrise-factory/runtime/internal/ownership"
	"github.com/onrise-factory/runtime/internal/procs"
)

// ownershipReplaySafe inspects attemptID's durable launch evidence
// (host.WithFencedHome) and reports whether its interrupted step may
// be reset and replayed. No evidence at all reports (true, nil):
// unchanged legacy/unfenced decision. The caller (recovery.go's
// Recover) requires every attempt's launch evidence safe.
//
// A launch that never crossed authorization is safe. One that did is
// safe only with independent drain proof; otherwise it fails closed.
// A crash before the PID is durably written leaves nothing to query --
// the one gap procs.VerifyLaunchReplaySafe does not close (K2 I5).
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

// reconcileLaunch decides via procs.VerifyLaunchReplaySafe; any error is not safe, not fatal.
func reconcileLaunch(ctx context.Context, launchDir string) (bool, error) {
	decision, err := procs.VerifyLaunchReplaySafe(ctx, launchDir)
	if err != nil {
		return false, nil
	}
	return decision == ownership.FencedDecision, nil
}

// stageIndexByName returns name's position among stages, or -1.
func stageIndexByName(stages []csfs.Stage, name string) int {
	for i, s := range stages {
		if s.Name == name {
			return i
		}
	}
	return -1
}
