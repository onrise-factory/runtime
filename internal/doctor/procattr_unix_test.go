//go:build linux || darwin

package doctor

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestCheckGit_KillsOrphanedGrandchildEvenAfterWrapperExits exercises
// the case a Getpgid(leader pid) lookup gets wrong: the fake git
// forks a grandchild that keeps the output pipe open, then the
// wrapper process itself exits (and gets reaped) almost immediately,
// well before the timeout fires. By the time killProcessGroup runs,
// the leader's own pid no longer names a live process at all, even
// though the process group it started (identified by that same
// number) is still alive and signalable through the grandchild.
func TestCheckGit_KillsOrphanedGrandchildEvenAfterWrapperExits(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "child.pid")
	installFakeBinary(t, "git", "(sleep 100 & echo $! > "+pidFile+")\nexit 0\n")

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

	time.Sleep(200 * time.Millisecond)
	// isProcessAlive (not a bare kill(pid, 0)) is the correct check
	// here: SIGKILL leaves a reparented orphan as a zombie until
	// whatever reaped it calls wait() on it, and kill(pid, 0) reports
	// a zombie's still-reserved pid as "alive" even though it has
	// already been killed and holds no resources.
	if alive, checked := isProcessAlive(pid); checked && alive {
		t.Errorf("grandchild pid %d is still alive after the check returned", pid)
	}
}
