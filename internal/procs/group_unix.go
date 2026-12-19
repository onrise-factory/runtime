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
// exists and is signalable: syscall.Kill(-pgid, 0) returns ESRCH once the
// group has no member left.
func groupIsEmpty(pgid int) bool {
	err := syscall.Kill(-pgid, 0)
	return errors.Is(err, syscall.ESRCH)
}

// ownProcessGroup returns the calling process's own process group id.
func ownProcessGroup() (int, error) {
	return syscall.Getpgid(0)
}

// processGroupID returns the current process group id of pid.
func processGroupID(pid int) (int, error) {
	return syscall.Getpgid(pid)
}
