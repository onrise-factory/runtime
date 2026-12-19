//go:build linux

package procs

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// TestFindStale_ExcludesZombieProcess proves that a zombie (exited but not
// yet reaped) process is treated as not alive, even though its start time
// in /proc/<pid>/stat still reads back unchanged: a zombie must never be
// mistaken for a live match and signalled.
func TestFindStale_ExcludesZombieProcess(t *testing.T) {
	cmd := exec.Command("sleep", "0.2") //nolint:gosec // test-only: fixed args, no attacker-controlled input
	if err := cmd.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	pid := cmd.Process.Pid
	t.Cleanup(func() { _, _ = cmd.Process.Wait() })

	// Record the real start time while the process is still alive, the
	// same way an identity would have been recorded before a restart: a
	// zombie's starttime field in /proc/<pid>/stat still reads back
	// unchanged, so excluding it must come from its state, not a start
	// time mismatch.
	live, err := DefaultLookup(pid)
	if err != nil {
		t.Fatalf("DefaultLookup(live): %v", err)
	}

	waitForZombie(t, pid)

	id := Identity{PID: pid, StartTime: live.StartTime, GroupID: pid}
	got, err := FindStale([]Identity{id}, DefaultLookup)
	if err != nil {
		t.Fatalf("FindStale: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("FindStale = %+v, want none (zombie, not alive, despite a matching start time)", got)
	}
}

// waitForZombie polls /proc/<pid>/stat directly (not via the package's own
// readStartTime, which is what this test exercises) until pid shows state
// Z or X, or fails the test after 2s.
func waitForZombie(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid)) //nolint:gosec // pid is caller-controlled, not attacker-controlled input
		if err == nil {
			if idx := strings.LastIndexByte(string(data), ')'); idx >= 0 {
				rest := strings.Fields(string(data[idx+1:]))
				if len(rest) > 0 && (rest[0] == "Z" || rest[0] == "X") {
					return
				}
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("process %d did not become a zombie within 2s", pid)
}
