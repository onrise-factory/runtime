package stub

import (
	"bufio"
	"encoding/json"
	"io"
	"os/exec"
	"sync"
	"time"

	"github.com/onrise-factory/runtime/spike/harness"
)

// agentHandle tracks the live agent process this (same) engine process
// started, so Cancel can wait for it to be reaped properly instead of
// leaving a zombie behind for the system's subreaper to notice on its own
// schedule. Keyed by Env.Home, since Start and Cancel run in the same
// process for these stub engines.
type agentHandle struct {
	cmd  *exec.Cmd
	done chan struct{}
}

var (
	agentHandlesMu sync.Mutex
	agentHandles   = map[string]*agentHandle{}
)

// spawnAgent starts env.AgentBinary against env.WorktreeDir, reads its
// stdout until the agent reports it has spawned its own child, and records
// both PIDs to procs.json. It deliberately does not wait for the agent or
// its child to finish: they are left running, as they would be while a real
// runtime-under-test sits at K2 ("while the agent process is running").
func spawnAgent(env *harness.Env) error {
	cmd := exec.Command(env.AgentBinary, //nolint:gosec // env.AgentBinary is the harness-built fakeagent binary path, never external input
		"-worktree="+env.WorktreeDir,
		"-sleep=1ms",
		"-child-sleep=2s",
		"-child-exit=0",
	)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}

	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	agentHandlesMu.Lock()
	agentHandles[env.Home] = &agentHandle{cmd: cmd, done: done}
	agentHandlesMu.Unlock()

	childPID, err := waitForSpawnChild(stdout)
	if err != nil {
		return err
	}

	// Listed child-before-parent: killing the child first while the agent
	// is still alive lets the agent's own blocked Wait() reap it
	// immediately, instead of leaving an orphaned zombie behind.
	return writeProcs(env, []procEntry{
		{PID: childPID, Role: "agent-child"},
		{PID: cmd.Process.Pid, Role: "agent"},
	})
}

// waitAgentExit blocks until the agent process started by spawnAgent for
// this env has been reaped, or timeout elapses, whichever comes first. It
// is a no-op if no agent was ever spawned for this env.
func waitAgentExit(env *harness.Env, timeout time.Duration) {
	agentHandlesMu.Lock()
	h := agentHandles[env.Home]
	agentHandlesMu.Unlock()
	if h == nil {
		return
	}
	select {
	case <-h.done:
	case <-time.After(timeout):
	}
}

// waitForSpawnChild scans r for the fakeagent's "spawn_child" JSONL line and
// returns the reported PID, draining (and discarding) any other lines.
func waitForSpawnChild(r io.Reader) (int, error) {
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		var action struct {
			Action string `json:"action"`
			PID    int    `json:"pid"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &action); err != nil {
			continue
		}
		if action.Action == "spawn_child" {
			go drainRemaining(scanner)
			return action.PID, nil
		}
	}
	if err := scanner.Err(); err != nil {
		return 0, err
	}
	return 0, io.ErrUnexpectedEOF
}

// drainRemaining consumes every remaining line from scanner so the agent's
// own stdout Write calls never block once the caller has stopped reading.
func drainRemaining(scanner *bufio.Scanner) {
	for scanner.Scan() {
		_ = scanner.Text()
	}
}
