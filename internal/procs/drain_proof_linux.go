//go:build linux

package procs

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"

	"golang.org/x/sys/unix"

	"github.com/onrise-factory/runtime/internal/ownership"
)

// drainProofFullCoverage is true on Linux: nil-CleanupErr already folds
// in reapAdoptedDescendants. A test may flip this to exercise Darwin's
// fail-closed path.
var drainProofFullCoverage = true

// drainProofAddrHash derives a short, fixed-length socket name from one
// attempt's own identity, never from fencedDir's length, so an ordinary
// (long or deep) attempt directory can never push a real address past
// AF_UNIX's limit. Server and client compute it identically, no extra IPC.
func drainProofAddrHash(fencedDir string, generation uint64, nonce string, helperPID int, helperStart int64) string {
	h := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%d\x00%s\x00%d\x00%d", fencedDir, generation, nonce, helperPID, helperStart)))
	return hex.EncodeToString(h[:12])
}

// openDrainProofListener binds to Linux's abstract AF_UNIX namespace,
// sidestepping sun_path's 108-byte limit and needing no filesystem
// cleanup -- there is no inode.
func openDrainProofListener(fencedDir string, permit ownership.Record) (net.Listener, func(), error) {
	addr := "@" + drainProofAddrHash(fencedDir, permit.Generation, permit.Nonce, permit.HelperPID, permit.HelperStart)
	ln, err := net.Listen("unix", addr)
	if err != nil {
		return nil, nil, err
	}
	return ln, func() { _ = ln.Close() }, nil
}

func drainProofDialAddr(fencedDir string, req DrainProofRequest) string {
	return "@" + drainProofAddrHash(fencedDir, req.Generation, req.Nonce, req.HelperPID, req.HelperStart)
}

// peerPID identifies the live peer via SO_PEERCRED, the kernel's own
// record -- never the path or anything claimed in-band.
func peerPID(conn *net.UnixConn) (int, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return 0, err
	}
	var ucred *unix.Ucred
	var operr error
	if err := raw.Control(func(fd uintptr) {
		ucred, operr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil {
		return 0, err
	}
	if operr != nil {
		return 0, operr
	}
	return int(ucred.Pid), nil
}
