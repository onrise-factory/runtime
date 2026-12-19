package stub

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"testing"

	"github.com/onrise-factory/runtime/spike/harness"
)

// These env var names configure TestHelperProcess, the re-exec'd
// "runtime" a matrix cell drives and kills for real. ONRISE_HELPER is the
// guard: without it, TestHelperProcess is a normal, no-op test under an
// ordinary `go test` run, exactly like this package's other tests; only a
// re-exec of the test binary that sets it turns this into an action.
const (
	envHelper      = "ONRISE_HELPER"
	envAction      = "ONRISE_HELPER_ACTION"
	envEngine      = "ONRISE_HELPER_ENGINE"
	envHome        = "ONRISE_HELPER_HOME"
	envWorktree    = "ONRISE_HELPER_WORKTREE"
	envGitHubAddr  = "ONRISE_HELPER_GITHUB_ADDR"
	envAgentBinary = "ONRISE_HELPER_AGENT_BINARY"
	envRunID       = "ONRISE_HELPER_RUN_ID"
	envStep        = "ONRISE_HELPER_STEP"
	envAttemptID   = "ONRISE_HELPER_ATTEMPT_ID"
	envGate        = "ONRISE_HELPER_GATE"
	envApprover    = "ONRISE_HELPER_APPROVER"
	envApproved    = "ONRISE_HELPER_APPROVED"
	envKillPoint   = "ONRISE_HELPER_KILL_POINT" // diagnostic only; the real kill decision is made by the parent reading fd 3, not by this process
)

// TestHelperProcess is not a test of this package: it is the "runtime"
// body a matrix cell re-execs as a separate OS process (the standard Go
// helper-process pattern), so that killing it is a real SIGKILL of a real
// process, not a simulated one inside the test's own process. Under a
// plain `go test` run (ONRISE_HELPER unset) it does nothing and passes.
func TestHelperProcess(t *testing.T) {
	if os.Getenv(envHelper) != "1" {
		return
	}

	// This process is always re-exec'd through startHelperProcess, which
	// always goes through harness.StartAnnouncingProcess -- so fd 3 and
	// fd 4 are always the real pipe ends by the time ONRISE_HELPER=1 gets
	// here. The marker and action checks below are still done before
	// wrapping either fd, matching spike/cmd/recovery/main.go's runChild:
	// never wrap an fd this process cannot first prove it owns.
	if os.Getenv(harness.AnnouncingFDsEnv) != "1" {
		fmt.Fprintln(os.Stderr, "helper: must be started by startHelperProcess, not invoked directly") //nolint:errcheck // best-effort diagnostic
		os.Exit(2)
	}
	e, ok := harness.Lookup(os.Getenv(envEngine))
	if !ok {
		fmt.Fprintf(os.Stderr, "helper: unknown engine %q\n", os.Getenv(envEngine)) //nolint:errcheck // best-effort diagnostic to the parent's captured stderr
		os.Exit(2)
	}
	action := os.Getenv(envAction)
	if !validHelperActions[action] {
		fmt.Fprintf(os.Stderr, "helper: unknown action %q\n", action) //nolint:errcheck // best-effort diagnostic to the parent's captured stderr
		os.Exit(2)
	}

	// Not deferred: this function always ends by calling os.Exit, which
	// skips deferred calls outright, so fd3/fd4 are closed explicitly on
	// the one path below that reaches them, same as the original code.
	fd3 := os.NewFile(3, "fd3")
	fd4 := os.NewFile(4, "fd4")
	ann := harness.NewAnnouncerWithAck(fd3, fd4)
	env := &harness.Env{
		Home:        os.Getenv(envHome),
		WorktreeDir: os.Getenv(envWorktree),
		GitHubAddr:  os.Getenv(envGitHubAddr),
		AgentBinary: os.Getenv(envAgentBinary),
		Announce:    ann.Announce,
		Status:      ann.Status,
	}
	run := harness.RunSpec{
		RunID:     os.Getenv(envRunID),
		Step:      os.Getenv(envStep),
		AttemptID: os.Getenv(envAttemptID),
	}

	var err error
	switch action {
	case "start":
		err = e.Start(context.Background(), env, run)
	case "approve":
		approved, _ := strconv.ParseBool(os.Getenv(envApproved))
		decision := harness.ApprovalDecision{
			Gate:     os.Getenv(envGate),
			Attempt:  run.AttemptID,
			Approver: os.Getenv(envApprover),
			Approved: approved,
		}
		err = e.Approve(context.Background(), env, decision)
	case "cancel":
		err = e.Cancel(context.Background(), env, run)
	}

	_ = fd3.Close()
	_ = fd4.Close()
	if err != nil {
		fmt.Fprintf(os.Stderr, "helper: action %q on engine %q failed: %v\n", //nolint:errcheck // best-effort diagnostic
			os.Getenv(envAction), os.Getenv(envEngine), err)
		os.Exit(1)
	}
	os.Exit(0)
}

var validHelperActions = map[string]bool{"start": true, "approve": true, "cancel": true}
