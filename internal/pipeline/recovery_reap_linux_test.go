//go:build linux

package pipeline

import (
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

// becomeSubreaperForTest marks this test binary's one process a Linux
// child subreaper for the test's duration: an orphan a killed agent
// leader leaves behind then reparents here, deterministically, instead
// of drifting toward PID 1 on a reap schedule this test cannot itself
// observe. This is what lets reapDescendant below prove a descendant
// is actually gone with a real wait4, never a timing guess.
func becomeSubreaperForTest(t *testing.T) {
	t.Helper()
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
		t.Fatalf("PR_SET_CHILD_SUBREAPER: %v", err)
	}
	t.Cleanup(func() { _ = unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 0, 0, 0, 0) })
}

// reapDescendant blocks until pid -- reparented to this now-subreaper
// test process once its own parent died -- is actually reaped: a real,
// blocking wait4 tied to this exact PID, not a bounded poll that could
// still be mid-flight when it gives up, or could coincidentally
// succeed only because of how fast this particular run happened to go.
func reapDescendant(t *testing.T, pid int) {
	t.Helper()
	var ws syscall.WaitStatus
	if _, err := syscall.Wait4(pid, &ws, 0, nil); err != nil {
		t.Fatalf("reaping descendant %d: %v", pid, err)
	}
}
