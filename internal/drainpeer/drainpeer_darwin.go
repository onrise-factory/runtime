//go:build darwin

package drainpeer

import (
	"net"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// drainSocketName is Darwin's filesystem socket name, inside a fenced
// attempt's own directory: Darwin has no abstract AF_UNIX namespace.
const drainSocketName = "procs-drain.sock"

// DialAddr computes the Darwin filesystem socket path the drain-proof
// listener binds to and DialVerified dials. A path exceeding sun_path
// (104 bytes) fails net.Listen; startDrainProofServer treats that as a
// non-fatal no-op, the same pinned limitation adoption already has.
func DialAddr(fencedDir string, _ uint64, _ string, _ int, _ int64) string {
	return filepath.Join(fencedDir, drainSocketName)
}

// peerPID identifies the live process on the other end via
// LOCAL_PEERPID, Darwin's SO_PEERCRED equivalent.
func peerPID(conn *net.UnixConn) (int, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return 0, err
	}
	var pid int
	var operr error
	if err := raw.Control(func(fd uintptr) {
		pid, operr = unix.GetsockoptInt(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERPID)
	}); err != nil {
		return 0, err
	}
	return pid, operr
}

// readStartTime reads pid's start time via sysctl kern.proc.pid,
// combining the kernel's BSD timeval (seconds, microseconds) into a
// single opaque int64 token -- the same value procs's own, broader
// identity checks read.
func readStartTime(pid int) (int64, error) {
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return 0, err
	}
	sec := int64(kp.Proc.P_starttime.Sec)
	usec := int64(kp.Proc.P_starttime.Usec)
	return sec*1_000_000 + usec, nil
}
