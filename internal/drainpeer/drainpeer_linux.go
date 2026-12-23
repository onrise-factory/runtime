//go:build linux

package drainpeer

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// DialAddr computes the Linux abstract-namespace address the
// drain-proof listener binds to and DialVerified dials -- derived from
// one attempt's own identity, sidestepping sun_path's 108-byte limit,
// with no filesystem cleanup needed since there is no inode.
func DialAddr(fencedDir string, generation uint64, nonce string, helperPID int, helperStart int64) string {
	return "@" + addrHash(fencedDir, generation, nonce, helperPID, helperStart)
}

// addrHash derives a short, fixed-length socket name from one attempt's
// own identity, never from fencedDir's length, so an ordinary (long or
// deep) attempt directory can never push a real address past AF_UNIX's
// limit. Linux-only: Darwin's own DialAddr builds a filesystem path
// directly and never calls this.
func addrHash(fencedDir string, generation uint64, nonce string, helperPID int, helperStart int64) string {
	h := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%d\x00%s\x00%d\x00%d", fencedDir, generation, nonce, helperPID, helperStart)))
	return hex.EncodeToString(h[:12])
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

// readStartTime reads pid's start time (clock ticks since boot) from
// /proc/<pid>/stat field 22 -- the same opaque, reuse-safe token
// procs's own, broader identity checks read. Duplicated minimally here
// (only the one field this package needs) rather than shared, since
// procs already imports ownership and ownership must import this
// package: procs cannot be imported back without a cycle.
func readStartTime(pid int) (int64, error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid)) //nolint:gosec // pid is kernel-reported, not attacker input
	if err != nil {
		return 0, err
	}
	closeIdx := bytes.LastIndexByte(data, ')')
	if closeIdx < 0 {
		return 0, fmt.Errorf("drainpeer: unexpected /proc/%d/stat format", pid)
	}
	rest := strings.Fields(string(data[closeIdx+1:]))
	const starttimeIndex = 22 - 3
	if len(rest) <= starttimeIndex {
		return 0, fmt.Errorf("drainpeer: /proc/%d/stat has too few fields", pid)
	}
	return strconv.ParseInt(rest[starttimeIndex], 10, 64)
}
