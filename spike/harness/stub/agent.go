package stub

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os/exec"
	"syscall"

	"github.com/onrise-factory/runtime/spike/harness"
)

// agentChildSleep is deliberately very long: the agent's own child must
// still be running whenever a test (or a real kill point) checks whether
// it is alive, with no dependency on racing a short natural timeout. Every
// caller that leaves it running is responsible for killing it.
const agentChildSleep = "24h"

type agentStarter func(*harness.Env) (*exec.Cmd, *bufio.Scanner, error)

// startAgent launches env.AgentBinary against env.WorktreeDir in its own
// process group (so the whole tree it starts can be stopped later with one
// signal to -pgid, even from a process that never held a live handle to
// it — see killGroup), and returns a scanner over its stdout for the
// caller to read action lines from as they arrive.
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
func awaitAction(scanner *bufio.Scanner, want string) (pid int, err error) {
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
