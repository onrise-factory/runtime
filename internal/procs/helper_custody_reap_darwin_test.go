//go:build darwin

package procs

import (
	"testing"
	"time"
)

// becomeSubreaperForTest is a no-op on Darwin: no child-subreaper
// mechanism exists here, so nothing can reparent a descendant to this
// test process for a direct, blocking reap the way Linux's does.
func becomeSubreaperForTest(t *testing.T) { t.Helper() }

// reapDescendant falls back to a bounded poll on Darwin, since this
// test process has no way to become pid's parent and wait4 it
// directly. This is a pre-existing platform limitation, not one this
// change introduces: groupMembersAllZombieOrGone is unconditionally
// ambiguous on Darwin too (group_darwin.go), for the same reason.
func reapDescendant(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for IsAlive(pid) {
		if time.Now().After(deadline) {
			t.Fatalf("descendant %d was never confirmed reaped", pid)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
