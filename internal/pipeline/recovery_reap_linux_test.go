//go:build linux

package pipeline

import (
	"syscall"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/procs"
	"golang.org/x/sys/unix"
)

// reapPollInterval and reapDeadline bound reapDescendant's WNOHANG
// poll, so a child that never becomes reapable fails loudly instead
// of hanging the suite.
const (
	reapPollInterval = 10 * time.Millisecond
	reapDeadline     = 5 * time.Second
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

// reapDescendant waits, bounded, until pid -- reparented to this
// now-subreaper test process once its own parent died -- is actually
// reaped: a real wait4, polled with WNOHANG rather than issued once
// blocking, so a pid that never becomes reapable cannot hang this
// call or the test binary's exit.
func reapDescendant(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(reapDeadline)
	for {
		var ws syscall.WaitStatus
		got, err := syscall.Wait4(pid, &ws, syscall.WNOHANG, nil)
		if err != nil {
			t.Fatalf("reaping descendant %d: %v", pid, err)
		}
		if got == pid {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("descendant %d was not reaped within %s (still alive: %v)", pid, reapDeadline, procs.IsAlive(pid))
		}
		time.Sleep(reapPollInterval)
	}
}
