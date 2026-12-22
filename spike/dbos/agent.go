package dbos

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os/exec"
	"syscall"
	"time"

	"github.com/onrise-factory/runtime/internal/procs"
	"github.com/onrise-factory/runtime/spike/harness"
)

// agentChildSleep is deliberately very long: the agent's own child must
// still be running whenever a kill point checks whether it is alive, with
// no dependency on racing a short natural timeout.
const agentChildSleep = "24h"

// startAgent launches env.AgentBinary against env.WorktreeDir in its own
// process group, mirroring spike/harness/stub/agent.go's startAgent
// (duplicated rather than imported -- stub is an internal package of
// P0-05, see design.md's package layout note).
func startAgent(env *harness.Env) (*exec.Cmd, *bufio.Scanner, error) {
	cmd := exec.Command(env.AgentBinary, //nolint:gosec // env.AgentBinary is the harness-built fakeagent binary path, never external input
		"-worktree="+env.WorktreeDir,
		"-sleep=1ms",
		"-child-sleep="+agentChildSleep,
		"-child-exit=0",
		"-child-record-dir="+env.Home,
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

// awaitAction scans for the next JSONL action line named want, returning
// its pid field (0 if absent). Lines for other actions are skipped.
func awaitAction(scanner *bufio.Scanner, want string) (int, error) {
	for scanner.Scan() {
		var action struct {
			Action string `json:"action"`
			PID    int    `json:"pid"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &action); err != nil {
			continue
		}
		if action.Action == want {
			return action.PID, nil
		}
	}
	if err := scanner.Err(); err != nil {
		return 0, err
	}
	return 0, io.ErrUnexpectedEOF
}

// drainAndReap consumes any remaining stdout from cmd and then reaps it,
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

// runAgentStep is the entire fakeagent spawn/track/await/kill sequence,
// run inside one dbos.RunAsStep closure (Assumption 4): spawn the agent,
// persist its PID to procs.json before announcing K2, wait for its edit
// and commit it, wait for it to report spawning its own child, stop the
// agent's whole process group, announce K3, then record the result commit.
// It is a direct adaptation of spike/harness/stub/engine.go's runAgent,
// minus the DBOS-step wrapping (added by its caller, runAttempt).
func runAgentStep(env *harness.Env, baseCommit string) (resultCommit string, err error) {
	cmd, scanner, err := startAgent(env)
	if err != nil {
		return "", err
	}
	tracked := false
	defer func() {
		if !tracked {
			cleanupErr := harness.KillProcessGroupUntilDead(cmd.Process.Pid, 5*time.Second)
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			err = errors.Join(err, cleanupErr)
		}
	}()
	existing, err := readProcs(env.Home)
	if err != nil {
		return "", err
	}
	id, err := procs.DefaultLookup(cmd.Process.Pid)
	if err != nil {
		return "", fmt.Errorf("reading identity of just-started agent pid %d: %w", cmd.Process.Pid, err)
	}
	if id.StartTime <= 0 || id.GroupID != cmd.Process.Pid {
		return "", fmt.Errorf("invalid identity of just-started agent pid %d", cmd.Process.Pid)
	}
	if err := writeProcs(env.Home, append(existing, procEntry{PID: id.PID, Role: "agent", StartTime: id.StartTime})); err != nil {
		return "", err
	}
	tracked = true
	if err := env.Announce(harness.KillPoint("K2")); err != nil {
		return "", err
	}

	if _, err := awaitAction(scanner, "edit_file"); err != nil {
		return "", fmt.Errorf("awaiting edit_file: %w", err)
	}
	if err := agentStepExtra(env.WorktreeDir); err != nil {
		return "", err
	}
	resultCommit, err = commitWorktree(env.WorktreeDir, "result")
	if err != nil {
		return "", err
	}

	if _, err := awaitAction(scanner, "spawn_child"); err != nil {
		return "", fmt.Errorf("awaiting spawn_child: %w", err)
	}

	if err := harness.KillProcessGroupUntilDead(cmd.Process.Pid, 5*time.Second); err != nil {
		return "", err
	}
	drainAndReap(cmd, scanner)

	if err := env.Announce(harness.KillPoint("K3")); err != nil {
		return "", err
	}
	if err := harness.RecordCommits(env.Home, baseCommit, resultCommit); err != nil {
		return "", err
	}
	return resultCommit, nil
}
