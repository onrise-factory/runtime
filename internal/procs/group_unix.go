//go:build unix

package procs

import (
	"errors"
	"syscall"
)

// signalGroup sends sig to every process in the group led by pgid.
func signalGroup(pgid int, sig syscall.Signal) error {
	return syscall.Kill(-pgid, sig)
}

// groupIsEmpty reports whether no LIVE process remains in the group led
// by pgid. syscall.Kill(-pgid, 0) returning ESRCH is the fast path: the
// group has nothing left at all. But a group can also hold only zombies
// -- already exited, merely waiting for whoever is now their parent to
// reap them -- and a zombie still answers kill(-pgid, 0) successfully.
// Stop's contract ("returns only when no member of the group is alive")
// means such a group must count as empty too, or Stop can block for as
// long as it takes some unrelated ancestor process to get around to
// reaping an adopted zombie -- which has nothing to do with how quickly
// Stop itself signals and polls, and on a busy host can run well past
// any grace period. groupMembersAllZombieOrGone (platform-specific: it
// enumerates by scanning /proc on Linux, by the kern.proc.pgrp sysctl on
// Darwin) tells zombie members apart from ones still actually running;
// if it cannot enumerate at all (ok false), fall back to today's
// behavior and treat the group as not yet empty.
func groupIsEmpty(pgid int) bool {
	if errors.Is(syscall.Kill(-pgid, 0), syscall.ESRCH) {
		return true
	}
	allZombie, ok := groupMembersAllZombieOrGone(pgid)
	return ok && allZombie
}

// ownProcessGroup returns the calling process's own process group id.
func ownProcessGroup() (int, error) {
	return syscall.Getpgid(0)
}

// processGroupID returns the current process group id of pid.
func processGroupID(pid int) (int, error) {
	return syscall.Getpgid(pid)
}
