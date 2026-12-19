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
	_, start, err := readProcStat(pid)
	return start, err
}

// isZombie is overridden by tests that need to inject a failure without an
// OS-level fault.
var isZombie = isZombieLinux

// isZombieLinux reports whether pid has already exited but not yet been
// reaped (proc(5) state Z or X): a zombie's starttime field still reads
// back unchanged, so this is a separate check from readStartTime.
func isZombieLinux(pid int) (bool, error) {
	state, _, err := readProcStat(pid)
	if err != nil {
		return false, err
	}
	return state == "Z" || state == "X", nil
}

// readProcStat reads /proc/<pid>/stat and returns its state (field 3) and
// starttime (field 22) fields.
func readProcStat(pid int) (state string, startTime int64, err error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid)) //nolint:gosec // pid is caller-controlled, not attacker-controlled input
	if err != nil {
		return "", 0, err
	}

	// comm (field 2) is parenthesized and may itself contain spaces or
	// parentheses, so split on the first '(' and the last ')' rather than
	// on whitespace.
	open := bytes.IndexByte(data, '(')
	closeIdx := bytes.LastIndexByte(data, ')')
	if open < 0 || closeIdx < 0 || closeIdx < open {
		return "", 0, fmt.Errorf("procs: unexpected /proc/%d/stat format", pid)
	}

	// The remainder after the closing paren starts at field 3 (state);
	// field 22 (starttime) is therefore at index 22-3 = 19.
	rest := strings.Fields(string(data[closeIdx+1:]))
	const stateIndex = 0
	const starttimeIndex = 22 - 3
	if len(rest) <= starttimeIndex {
		return "", 0, fmt.Errorf("procs: /proc/%d/stat has too few fields", pid)
	}

	start, err := strconv.ParseInt(rest[starttimeIndex], 10, 64)
	if err != nil {
		return "", 0, fmt.Errorf("procs: parse starttime for pid %d: %w", pid, err)
	}
	return rest[stateIndex], start, nil
}
