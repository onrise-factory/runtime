//go:build darwin

package procs

import (
	"os"

	"golang.org/x/sys/unix"
)

// darwinZombieState is SZOMB from <sys/proc.h>: "awaiting collection by
// parent." golang.org/x/sys/unix does not export this constant, and its
// value is part of the stable BSD process-state ABI, not something a
// kernel update changes.
const darwinZombieState = 5

// readStartTime is overridden by tests that need to inject a failure
// without an OS-level fault.
var readStartTime = readStartTimeDarwin

// readStartTimeDarwin reads a process's start time via sysctl
// kern.proc.pid, combining the kernel's BSD timeval (seconds,
// microseconds) into a single opaque int64 token. The returned value is
// opaque: compare it only against another read of the same, still-running
// PID. It does not treat a zombie specially: Start calls this for a
// process it just launched, and a short-lived command can already be a
// zombie (exited, not yet reaped) by the time Start gets here, which must
// not make Start fail. The zombie-is-not-alive policy belongs to
// isZombie, used only by the liveness lookup (FindStale/StopIdentity),
// not here.
func readStartTimeDarwin(pid int) (int64, error) {
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return 0, err
	}
	sec := int64(kp.Proc.P_starttime.Sec)
	usec := int64(kp.Proc.P_starttime.Usec)
	return sec*1_000_000 + usec, nil
}

// isZombie is overridden by tests that need to inject a failure without an
// OS-level fault.
var isZombie = isZombieDarwin

// isZombieDarwin reports whether pid has already exited but not yet been
// reaped (p_stat SZOMB): a zombie's starttime field still reads back
// unchanged, so this is a separate check from readStartTime.
func isZombieDarwin(pid int) (bool, error) {
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return false, err
	}
	return int(kp.Proc.P_stat) == darwinZombieState, nil
}

// exitedChildGroup reads the process-table group of this helper's
// still-waitable child. Getpgid can return ESRCH for a Darwin zombie.
func exitedChildGroup(pid int, start int64) (int, error) {
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return 0, err
	}
	actualStart := int64(kp.Proc.P_starttime.Sec)*1_000_000 + int64(kp.Proc.P_starttime.Usec)
	if int(kp.Proc.P_pid) != pid || int(kp.Eproc.Ppid) != os.Getpid() || actualStart != start || int(kp.Proc.P_stat) != darwinZombieState {
		return 0, ErrStaleIdentity
	}
	return int(kp.Eproc.Pgid), nil
}
