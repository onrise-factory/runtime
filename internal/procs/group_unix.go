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

// groupIsEmpty reports whether no process in the group led by pgid still
// exists and is signalable: syscall.Kill(-pgid, 0) returning ESRCH is the
// only way a group counts as empty here. This is deliberately the strict
// check, used only during the grace period before SIGKILL: a group member
// that has already exited but not yet been reaped still answers
// kill(-pgid, 0) successfully, and during grace that is exactly correct --
// it is still a reason to go on to SIGKILL rather than decide the group
// emptied on its own. The zombie-aware alternative, groupIsEmptyAfterKill,
// is not safe to use here: on Linux it enumerates /proc in two passes
// (list, then read each member), and a member that forks a new child
// between those passes and then exits can make the scan report "empty"
// while that new, unsignaled child is still alive. groupIsEmptyAfterKill
// closes that race by relying on SIGKILL already having been sent to
// every current member; before SIGKILL, nothing stops a member from
// forking, so only the strict check is safe here.
func groupIsEmpty(pgid int) bool {
	return errors.Is(syscall.Kill(-pgid, 0), syscall.ESRCH)
}

// groupIsEmptyAfterKill reports whether no LIVE process remains in the
// group led by pgid. Call this only once SIGKILL has already been sent to
// the whole group (pollGroupEmptyNoDeadline's contract) -- unlike
// groupIsEmpty, it also counts a group holding only zombies (already
// exited, merely waiting for whoever is now their parent to reap them) as
// empty, since a zombie still answers kill(-pgid, 0) successfully and
// Stop's contract ("returns only when no member of the group is alive")
// means such a group must count as empty too, or Stop can block for as
// long as it takes some unrelated ancestor process to get around to
// reaping an adopted zombie.
//
// It is safe to use the zombie-aware scan here, after SIGKILL, because a
// process that already has a pending fatal signal cannot go on to fork a
// new, live child: on Linux, copy_process (kernel/fork.c) checks for a
// pending fatal signal and aborts the fork, and even without that check
// fork() recalculates pending signals before returning to user space and
// forces the exit anyway (this is also why the Go runtime's own
// os/exec.Cmd.Start never races a SIGKILL against a child's own fork
// calls). Every process that was a member of pgid when SIGKILL was sent
// receives it atomically as part of that one kill(-pgid, SIGKILL) call,
// so none of them can have completed a fork after that point and before
// dying -- which is exactly the race groupIsEmpty avoids by not scanning
// before SIGKILL. The author found no equivalent documented source for
// Darwin's XNU kernel confirming this explicitly, only the general
// POSIX/BSD signal-delivery model, which gives SIGKILL the same
// uncatchable, undeferrable semantics; this is called out, not asserted
// as independently verified for Darwin.
//
// kill(-pgid, 0) returning EPERM means a member exists that this process
// cannot signal; report not-empty without even trying to enumerate,
// since a hidepid=2 policy could hide that same member from the scan
// entirely. groupMembersAllZombieOrGone (platform-specific: it
// enumerates by scanning /proc on Linux, by the kern.proc.pgrp sysctl on
// Darwin) is itself conservative: if it cannot enumerate at all, or
// cannot read a given member for any reason other than that member no
// longer existing, it reports not-empty rather than guess.
func groupIsEmptyAfterKill(pgid int) bool {
	err := syscall.Kill(-pgid, 0)
	if errors.Is(err, syscall.ESRCH) {
		return true
	}
	if errors.Is(err, syscall.EPERM) {
		return false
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
