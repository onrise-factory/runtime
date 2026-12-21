package main

import (
	"bufio"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
)

func buildFakeAgent(t *testing.T) string {
	t.Helper()
	binPath := filepath.Join(t.TempDir(), "fakeagent")
	cmd := exec.Command("go", "build", "-o", binPath, ".") //nolint:gosec // test-only: fixed args plus a t.TempDir() path, no attacker-controlled input
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build fakeagent: %v\n%s", err, out)
	}
	return binPath
}

func TestFakeAgent_EditsOneFile_WritesJSONL_SpawnsOneChild(t *testing.T) {
	binPath := buildFakeAgent(t)
	worktree := t.TempDir()

	cmd := exec.Command(binPath, "-worktree="+worktree, "-sleep=1ms", "-child-sleep=300ms", "-child-exit=0") //nolint:gosec // test-only: binPath is the binary this test just built
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}

	var editLines, spawnLines, childExitedLines int
	var childPID int
	checkedAlive := false

	scanner := bufio.NewScanner(stdout)
	for scanner.Scan() {
		line := scanner.Bytes()
		var action struct {
			Action string `json:"action"`
			PID    int    `json:"pid"`
		}
		if err := json.Unmarshal(line, &action); err != nil {
			t.Fatalf("unmarshal action line %q: %v", line, err)
		}
		switch action.Action {
		case "edit_file":
			editLines++
		case "spawn_child":
			spawnLines++
			childPID = action.PID
			if err := syscall.Kill(childPID, 0); err != nil {
				t.Errorf("child pid %d not alive right after spawn_child announcement: %v", childPID, err)
			} else {
				checkedAlive = true
			}
		case "child_exited":
			childExitedLines++
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("scanner: %v", err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("Wait: %v", err)
	}

	if editLines != 1 {
		t.Errorf("edit_file lines = %d, want 1", editLines)
	}
	if spawnLines != 1 {
		t.Errorf("spawn_child lines = %d, want exactly 1 (one child process)", spawnLines)
	}
	if childExitedLines != 1 {
		t.Errorf("child_exited lines = %d, want 1", childExitedLines)
	}
	if !checkedAlive {
		t.Errorf("never observed the child process alive before it exited")
	}

	entries, err := os.ReadDir(worktree)
	if err != nil {
		t.Fatalf("ReadDir(worktree): %v", err)
	}
	if len(entries) == 0 {
		t.Fatalf("worktree has no files after run; want the agent to have edited one")
	}
	edited := filepath.Join(worktree, entries[0].Name())
	data, err := os.ReadFile(edited) //nolint:gosec // test-only: edited is a path this test itself derived from worktree's own listing
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", edited, err)
	}
	if len(data) == 0 {
		t.Errorf("edited file %s is empty, want agent's edit", edited)
	}
}

func TestFakeAgent_LabelsHarnessEditByInvocation(t *testing.T) {
	binPath := buildFakeAgent(t)
	worktree := t.TempDir()
	for _, role := range []string{"original", "replay"} {
		cmd := exec.Command(binPath, "-worktree="+worktree, "-edit-role="+role, "-child-sleep=1ms") //nolint:gosec // test-owned binary and worktree
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("fakeagent %s: %v: %s", role, err, out)
		}
	}
	data, err := os.ReadFile(filepath.Join(worktree, "agent-edit.txt")) //nolint:gosec // fixed fixture file under this test's private worktree
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "edited by original\nedited by replay\n" {
		t.Errorf("agent edit = %q, want role labels in invocation order", data)
	}
}
