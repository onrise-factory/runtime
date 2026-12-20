//go:build linux

package procs

import (
	"errors"
	"os"
	"strconv"
	"syscall"
)

// groupMembersAllZombieOrGone scans /proc for every process whose process
// group (proc(5) field 5, pgrp) equals pgid, and reports whether every one
// it finds is already a zombie: exited, but only waiting for whoever is
// now its parent to reap it. kill(-pgid, 0) still succeeds as long as such
// a zombie remains, which groupIsEmptyAfterKill must not mistake for a
// live group member. ok is false if /proc could not be listed at all, in
// which case the caller should fall back to treating the group as not yet
// empty.
//
// A pid's stat read can fail for reasons other than that pid being gone:
// under hidepid=1, another user's entry is listed but unreadable
// (EACCES), and statErrMeansGone only treats a not-exist error as "this
// pid is gone" for exactly that reason -- anything else is treated as "a
// process might still be here that this scan simply could not read,"
// which must make the whole scan report not-empty rather than silently
// skip that pid as if it had exited.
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
			if statErrMeansGone(statErr) {
				continue
			}
			return false, true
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

// statErrMeansGone reports whether err, from reading a process's /proc
// stat entry, means that process no longer exists at all (ENOENT: its
// /proc/<pid> directory is simply gone), as opposed to existing but being
// unreadable for some other reason -- a hidepid policy, a permission
// error, a malformed read. Only a definite not-exist result may be
// treated as "gone"; anything else must be treated conservatively, as a
// process that might still be alive and simply could not be read.
func statErrMeansGone(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH)
}
