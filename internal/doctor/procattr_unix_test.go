//go:build linux || darwin

package doctor

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestCheckGit_ReturnsWithinBoundWhenLeaderExitsButGrandchildHoldsPipe
// covers the case a leader that exits on its own, rather than timing
// out, is not doctor's to clean up after: a forked grandchild can
// still hold the output pipe open past that exit, in both the exit-0
// and the nonzero-exit case, and WaitDelay alone — not a group
// signal — must still bound how long checkGit waits for it. The test
// kills the grandchild itself in Cleanup; nothing in checkGit is
// expected to.
func TestCheckGit_ReturnsWithinBoundWhenLeaderExitsButGrandchildHoldsPipe(t *testing.T) {
	tests := []struct {
		name     string
		exitCode string
	}{
		{"leader exits zero", "exit 0"},
		{"leader exits nonzero", "exit 7"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			pidFile := filepath.Join(dir, "child.pid")
			installFakeBinary(t, "git", "(sleep 100 & echo $! > "+pidFile+")\n"+tt.exitCode+"\n")

			start := time.Now()
			check := checkGit(context.Background())
			elapsed := time.Since(start)

			if elapsed > 6*time.Second {
				t.Fatalf("elapsed = %v, want within the per-check bound", elapsed)
			}
			if check.Level == OK {
				t.Errorf("Level = OK, want non-OK: git --version produced no parseable version")
			}

			raw, err := os.ReadFile(pidFile) //nolint:gosec // path is built from t.TempDir(), not external input
			if err != nil {
				t.Fatalf("read grandchild pid file: %v", err)
			}
			pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
			if err != nil {
				t.Fatalf("parse grandchild pid %q: %v", raw, err)
			}
			t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
		})
	}
}

// TestCheckGit_CleanFastExitNeverSignalsTheGroup proves a command
// that exits cleanly and fast never has its process group signaled:
// an earlier, now-removed unconditional cleanup did this after every
// call, which is wrong once Wait has reaped every member of a group —
// the kernel is then free to reuse that pgid number for an unrelated
// process group, and signaling it anyway could kill something this
// check never started. The fake git here backgrounds a sibling
// process that does not hold the output pipe open (its own output is
// redirected away), so the main command still returns quickly and
// cleanly; that sibling surviving afterward is the proof nothing
// signaled the group.
func TestCheckGit_CleanFastExitNeverSignalsTheGroup(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "sibling.pid")
	installFakeBinary(t, "git", "(sleep 5 >/dev/null 2>&1 & echo $! > "+pidFile+")\necho 'git version 9.9.9'\nexit 0\n")

	check := checkGit(context.Background())

	if check.Level != OK {
		t.Fatalf("Level = %v, want OK (detail: %s)", check.Level, check.Detail)
	}

	raw, err := os.ReadFile(pidFile) //nolint:gosec // path is built from t.TempDir(), not external input
	if err != nil {
		t.Fatalf("read sibling pid file: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatalf("parse sibling pid %q: %v", raw, err)
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })

	if alive, checked := isProcessAlive(pid); !checked || !alive {
		t.Errorf("sibling pid %d was killed even though the command exited cleanly", pid)
	}
}
