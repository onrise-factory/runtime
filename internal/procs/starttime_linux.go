//go:build linux

package procs

import (
	"bytes"
	"fmt"
	"os"
	"strconv"
	"strings"
)

// readStartTime is overridden by tests that need to inject a failure
// without an OS-level fault.
var readStartTime = readStartTimeLinux

// readStartTimeLinux reads a process's start time, in clock ticks since
// boot, from /proc/<pid>/stat (proc(5) field 22). The returned value is an
// opaque token: compare it only against another read of the same,
// still-running PID. It does not treat a zombie specially: Start calls
// this for a process it just launched, and a short-lived command can
// already be a zombie (exited, not yet reaped) by the time Start gets
// here, which must not make Start fail. The zombie-is-not-alive policy
// belongs to isZombie, used only by the liveness lookup
// (FindStale/StopIdentity), not here.
func readStartTimeLinux(pid int) (int64, error) {
	_, start, _, _, err := readProcStat(pid)
	return start, err
}

// isZombie is overridden by tests that need to inject a failure without an
// OS-level fault.
var isZombie = isZombieLinux

// isZombieLinux reports whether pid has already exited but not yet been
// reaped (proc(5) state Z or X): a zombie's starttime field still reads
// back unchanged, so this is a separate check from readStartTime.
func isZombieLinux(pid int) (bool, error) {
	state, _, _, _, err := readProcStat(pid)
	if err != nil {
		return false, err
	}
	return state == "Z" || state == "X", nil
}

// exitedChildGroup reads the unreaped child's recorded group when Getpgid
// races its exit. A live or changed identity never authorizes a group.
func exitedChildGroup(pid int, start int64) (int, error) {
	state, actualStart, group, _, err := readProcStat(pid)
	if err != nil {
		return 0, err
	}
	if actualStart != start || (state != "Z" && state != "X") {
		return 0, ErrStaleIdentity
	}
	return group, nil
}

// readProcStat reads /proc/<pid>/stat and returns its state (field 3),
// starttime (field 22), pgrp (field 5, the process group id) and ppid
// (field 4, the parent process id) fields.
func readProcStat(pid int) (state string, startTime int64, pgrp int, ppid int, err error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid)) //nolint:gosec // pid is caller-controlled, not attacker-controlled input
	if err != nil {
		return "", 0, 0, 0, err
	}

	// comm (field 2) is parenthesized and may itself contain spaces or
	// parentheses, so split on the first '(' and the last ')' rather than
	// on whitespace.
	open := bytes.IndexByte(data, '(')
	closeIdx := bytes.LastIndexByte(data, ')')
	if open < 0 || closeIdx < 0 || closeIdx < open {
		return "", 0, 0, 0, fmt.Errorf("procs: unexpected /proc/%d/stat format", pid)
	}

	// The remainder after the closing paren starts at field 3 (state);
	// field 4 (ppid), field 5 (pgrp) and field 22 (starttime) are
	// therefore at indices 4-3=1, 5-3=2 and 22-3=19.
	rest := strings.Fields(string(data[closeIdx+1:]))
	const stateIndex = 0
	const ppidIndex = 4 - 3
	const pgrpIndex = 5 - 3
	const starttimeIndex = 22 - 3
	if len(rest) <= starttimeIndex {
		return "", 0, 0, 0, fmt.Errorf("procs: /proc/%d/stat has too few fields", pid)
	}

	ppidVal, err := strconv.Atoi(rest[ppidIndex])
	if err != nil {
		return "", 0, 0, 0, fmt.Errorf("procs: parse ppid for pid %d: %w", pid, err)
	}
	pgrpVal, err := strconv.Atoi(rest[pgrpIndex])
	if err != nil {
		return "", 0, 0, 0, fmt.Errorf("procs: parse pgrp for pid %d: %w", pid, err)
	}
	start, err := strconv.ParseInt(rest[starttimeIndex], 10, 64)
	if err != nil {
		return "", 0, 0, 0, fmt.Errorf("procs: parse starttime for pid %d: %w", pid, err)
	}
	return rest[stateIndex], start, pgrpVal, ppidVal, nil
}
