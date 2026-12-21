//go:build darwin

package procs

import "syscall"

func processMissing(pid int) bool {
	return syscall.Kill(pid, 0) == syscall.ESRCH
}
