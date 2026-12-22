//go:build !linux

package pipeline

import (
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/procs"
)

// becomeSubreaperForTest is a no-op off Linux: no child-subreaper
// mechanism exists here, so nothing can reparent a descendant to this
// test process for a direct, blocking reap the way Linux's does.
func becomeSubreaperForTest(t *testing.T) { t.Helper() }

// reapDescendant falls back to a bounded poll off Linux, since this
// test process has no way to become pid's parent and wait4 it
// directly. This is a pre-existing platform limitation, not one this
// change introduces: procs' own groupMembersAllZombieOrGone is
// unconditionally ambiguous on Darwin too, for the same reason.
func reapDescendant(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for procs.IsAlive(pid) {
		if time.Now().After(deadline) {
			t.Fatalf("descendant %d was never confirmed reaped", pid)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
