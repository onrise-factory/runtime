package sqlitesm

import (
	"fmt"
	"testing"

	"github.com/onrise-factory/runtime/spike/harness"
)

// TestRunAgent_ErrorAfterStart_KillsAndReapsAgent is the regression test
// for a bug where an error on any path after the fakeagent process had
// already started -- here, env.Announce failing at K2, right after
// procs.json durably recorded the real agent PID -- left that process
// running: runAgent must kill and reap it on every such error path, not
// just the happy path.
func TestRunAgent_ErrorAfterStart_KillsAndReapsAgent(t *testing.T) {
	env := testEnv(t)
	env.Announce = func(kp harness.KillPoint) error {
		if kp == "K2" {
			return fmt.Errorf("forced announce failure for test")
		}
		return nil
	}

	_, err := runAgent(env)
	if err == nil {
		t.Fatalf("runAgent: want an error from the forced K2 announce failure, got nil")
	}

	if ok, detail := harness.CheckI5(harness.ProcsPath(env.Home)); !ok {
		t.Errorf("CheckI5 failed: %s (agent process leaked after an error path)", detail)
	}
}
