//go:build linux

package procs

import (
	"os"
	"strconv"
)

// groupMembersAllZombieOrGone scans /proc for every process whose process
// group (proc(5) field 5, pgrp) equals pgid, and reports whether every one
// it finds is already a zombie: exited, but only waiting for whoever is
// now its parent to reap it. kill(-pgid, 0) still succeeds as long as such
// a zombie remains, which groupIsEmpty must not mistake for a live group
// member. ok is false if /proc could not be listed at all, in which case
// the caller should fall back to treating the group as not yet empty.
func groupMembersAllZombieOrGone(pgid int) (allZombie, ok bool) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return false, false
	}
	for _, entry := range entries {
		pid, convErr := strconv.Atoi(entry.Name())
		if convErr != nil {
			continue
		}
		state, _, pgrp, statErr := readProcStat(pid)
		if statErr != nil {
			// Gone by the time we looked: not a live member either way.
			continue
		}
		if pgrp != pgid {
			continue
		}
		if state != "Z" && state != "X" {
			return false, true
		}
	}
	return true, true
}
