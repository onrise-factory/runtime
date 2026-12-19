//go:build darwin

package procs

import "golang.org/x/sys/unix"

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
// PID. A zombie process (p_stat SZOMB) is reported as errZombieProcess: it
// has already exited and is not an alive process a caller should treat as
// a match.
func readStartTimeDarwin(pid int) (int64, error) {
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return 0, err
	}

	if int(kp.Proc.P_stat) == darwinZombieState {
		return 0, errZombieProcess
	}

	sec := int64(kp.Proc.P_starttime.Sec)
	usec := int64(kp.Proc.P_starttime.Usec)
	return sec*1_000_000 + usec, nil
}
