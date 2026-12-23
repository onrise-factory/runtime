//go:build darwin

package procs

import (
	"net"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"

	"github.com/onrise-factory/runtime/internal/ownership"
)

// drainProofFullCoverage is false on Darwin: no subreaper equivalent, so
// a nil CleanupErr proves only the signalled group. See
// drainProofServer.handle.
var drainProofFullCoverage = false

// drainProofSocketName is Darwin's filesystem socket name, inside a
// fenced attempt's own directory.
const drainProofSocketName = "procs-drain.sock"

// openDrainProofListener binds inside the attempt's own directory, since
// Darwin has no abstract AF_UNIX namespace. A path exceeding sun_path
// (104 bytes) fails net.Listen; startDrainProofServer treats that as a
// non-fatal no-op, the same pinned limitation adoption already has here.
func openDrainProofListener(fencedDir string, permit ownership.Record) (net.Listener, func(), error) {
	_ = permit
	path := filepath.Join(fencedDir, drainProofSocketName)
	_ = os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, nil, err
	}
	_ = os.Chmod(path, 0o600)
	return ln, func() { _ = ln.Close(); _ = os.Remove(path) }, nil
}

func drainProofDialAddr(fencedDir string, _ DrainProofRequest) string {
	return filepath.Join(fencedDir, drainProofSocketName)
}

// peerPID identifies the live process on the other end via LOCAL_PEERPID,
// Darwin's SO_PEERCRED equivalent.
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
