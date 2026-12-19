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
// still-running PID. A zombie process (state Z or X) is reported as
// errZombieProcess: it has already exited and is not an alive process a
// caller should treat as a match.
func readStartTimeLinux(pid int) (int64, error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid)) //nolint:gosec // pid is caller-controlled, not attacker-controlled input
	if err != nil {
		return 0, err
	}

	// comm (field 2) is parenthesized and may itself contain spaces or
	// parentheses, so split on the first '(' and the last ')' rather than
	// on whitespace.
	open := bytes.IndexByte(data, '(')
	closeIdx := bytes.LastIndexByte(data, ')')
	if open < 0 || closeIdx < 0 || closeIdx < open {
		return 0, fmt.Errorf("procs: unexpected /proc/%d/stat format", pid)
	}

	// The remainder after the closing paren starts at field 3 (state);
	// field 22 (starttime) is therefore at index 22-3 = 19.
	rest := strings.Fields(string(data[closeIdx+1:]))
	const stateIndex = 0
	const starttimeIndex = 22 - 3
	if len(rest) <= starttimeIndex {
		return 0, fmt.Errorf("procs: /proc/%d/stat has too few fields", pid)
	}

	if state := rest[stateIndex]; state == "Z" || state == "X" {
		return 0, errZombieProcess
	}

	start, err := strconv.ParseInt(rest[starttimeIndex], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("procs: parse starttime for pid %d: %w", pid, err)
	}
	return start, nil
}
