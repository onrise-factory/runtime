//go:build darwin

package procs

import "golang.org/x/sys/unix"

// readStartTime reads a process's start time via sysctl kern.proc.pid,
// combining the kernel's BSD timeval (seconds, microseconds) into a single
// opaque int64 token. The returned value is opaque: compare it only
// against another read of the same, still-running PID.
func readStartTime(pid int) (int64, error) {
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return 0, err
	}

	sec := int64(kp.Proc.P_starttime.Sec)
	usec := int64(kp.Proc.P_starttime.Usec)
	return sec*1_000_000 + usec, nil
}
