//go:build darwin

package procs

import "golang.org/x/sys/unix"

// groupMembersAllZombieOrGone lists every process in pgid's process group
// via the kern.proc.pgrp sysctl and reports whether every one still listed
// is already a zombie (p_stat SZOMB): exited, but only waiting for
// whoever is now its parent to reap it. kill(-pgid, 0) still succeeds as
// long as such a zombie remains, which groupIsEmptyAfterKill must not
// mistake for a live group member. ok is false if the sysctl itself
// failed, in which case the caller should fall back to treating the
// group as not yet empty -- this also covers a member the sysctl could
// not report for any reason, conservatively, the same as the Linux scan
// does for a single unreadable pid.
func groupMembersAllZombieOrGone(pgid int) (allZombie, ok bool) {
	procs, err := unix.SysctlKinfoProcSlice("kern.proc.pgrp", pgid)
	if err != nil {
		return false, false
	}
	for _, kp := range procs {
		if int(kp.Proc.P_stat) != darwinZombieState {
			return false, true
		}
	}
	return true, true
}
