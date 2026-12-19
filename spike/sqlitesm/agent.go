package sqlitesm

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/onrise-factory/runtime/spike/harness"
)

// agentChildSleep is deliberately very long: the agent's own child must
// still be running whenever a kill point checks whether it is alive, with
// no dependency on racing a short natural timeout. Every caller that
// leaves it running is responsible for killing it.
const agentChildSleep = "24h"

func procsPath(env *harness.Env) string { return filepath.Join(env.Home, "procs.json") }

// procEntry mirrors the shape spike/harness's CheckI5 reads from procs.json.
type procEntry struct {
	PID  int    `json:"pid"`
	Role string `json:"role"`
}

func readProcs(env *harness.Env) ([]procEntry, error) {
	data, err := os.ReadFile(procsPath(env)) //nolint:gosec // env.Home is a harness-controlled per-iteration directory, never external input
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var entries []procEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		return nil, err
	}
	return entries, nil
}

func writeProcs(env *harness.Env, entries []procEntry) error {
	b, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	tmp := procsPath(env) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, procsPath(env))
}

// startAgent launches env.AgentBinary against env.WorktreeDir in its own
// process group (so the whole tree it starts can be stopped later with
// one signal to -pgid), and returns a scanner over its stdout for the
// caller to read action lines from as they arrive.
func startAgent(env *harness.Env) (*exec.Cmd, *bufio.Scanner, error) {
	cmd := exec.Command(env.AgentBinary, //nolint:gosec // env.AgentBinary is the harness-built fakeagent binary path, never external input
		"-worktree="+env.WorktreeDir,
		"-sleep=1ms",
		"-child-sleep="+agentChildSleep,
		"-child-exit=0",
	)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}
	return cmd, bufio.NewScanner(stdout), nil
}

// awaitAction scans for the next JSONL action line named want. Lines for
// other actions are skipped.
func awaitAction(scanner *bufio.Scanner, want string) error {
	for scanner.Scan() {
		var action struct {
			Action string `json:"action"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &action); err != nil {
			continue
		}
		if action.Action == want {
			return nil
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	return io.ErrUnexpectedEOF
}

// drainAndReap consumes any remaining stdout from cmd (so its Write calls
// never block once the caller has stopped reading) and then reaps it,
// logging anything other than a normal (possibly killed) exit.
func drainAndReap(cmd *exec.Cmd, scanner *bufio.Scanner) {
	for scanner.Scan() {
		_ = scanner.Text()
	}
	if err := cmd.Wait(); err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			log.Printf("fakeagent wait: %v", err)
		}
	}
}

// killGroup sends SIGKILL to every process in pgid's process group,
// treating "no such process" as success.
func killGroup(pgid int) error {
	if pgid <= 0 {
		return nil
	}
	err := syscall.Kill(-pgid, syscall.SIGKILL)
	if err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}

// killGroupUntilDead sends SIGKILL to pgid's process group and keeps
// re-sending it, on every poll tick, until harness.ProcessGroupAlive(pgid)
// reports false or timeout elapses.
func killGroupUntilDead(pgid int, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		if err := killGroup(pgid); err != nil {
			return err
		}
		if !harness.ProcessGroupAlive(pgid) {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("process group %d did not fully exit within %s", pgid, timeout)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// cleanupLeftoverProcesses kills, best-effort, the whole process group of
// every agent entry recorded in procs.json -- the fallback for a process
// an earlier, interrupted attempt left running.
func cleanupLeftoverProcesses(env *harness.Env) error {
	entries, err := readProcs(env)
	if err != nil {
		return err
	}
	for _, p := range entries {
		if p.Role != "agent" {
			continue
		}
		if err := killGroupUntilDead(p.PID, 5*time.Second); err != nil {
			return err
		}
	}
	return nil
}

// runAgent spawns env.AgentBinary, persists its PID before announcing K2
// (merged with whatever procs.json already has), awaits its edit and
// commits it, then stops its process group before announcing K3. It does
// not write to the engine's SQLite database or the engine-neutral commits
// file -- callers (engine.go's ensureResult) do that after this returns.
//
// Every return after startAgent succeeds leaves a real, already-started
// agent process behind unless something kills and reaps it: the deferred
// cleanup below does that on every path except the happy one, which does
// it itself (and sets reaped so the deferred copy becomes a no-op).
func runAgent(env *harness.Env) (resultCommit string, err error) {
	cmd, scanner, err := startAgent(env)
	if err != nil {
		return "", err
	}
	reaped := false
	defer func() {
		if reaped {
			return
		}
		if cmd.Process != nil {
			_ = killGroupUntilDead(cmd.Process.Pid, 5*time.Second)
		}
		drainAndReap(cmd, scanner)
	}()

	existing, err := readProcs(env)
	if err != nil {
		return "", err
	}
	if err := writeProcs(env, append(existing, procEntry{PID: cmd.Process.Pid, Role: "agent"})); err != nil {
		return "", err
	}
	if err := announce(env, "K2"); err != nil {
		return "", err
	}

	if err := awaitAction(scanner, "edit_file"); err != nil {
		return "", fmt.Errorf("awaiting edit_file: %w", err)
	}
	resultCommit, err = commitWorktree(env.WorktreeDir, "result")
	if err != nil {
		return "", err
	}

	if err := awaitAction(scanner, "spawn_child"); err != nil {
		return "", fmt.Errorf("awaiting spawn_child: %w", err)
	}

	if err := killGroupUntilDead(cmd.Process.Pid, 5*time.Second); err != nil {
		return "", err
	}
	reaped = true
	drainAndReap(cmd, scanner)

	if err := announce(env, "K3"); err != nil {
		return "", err
	}
	return resultCommit, nil
}
