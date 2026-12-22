//go:build linux

package procs

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

// drives runDrainProofScenario (drain_proof_test.go) inside its own PID
// namespace, with catatonit as init, for the same reason
// TestLifecycle_Namespaced_* does: a real setsid(2) descendant and real
// subreaper adoption, isolated from this test runner's own process tree.
func TestDrainProof_Namespaced_GenuineLauncherLoss_ReplacementClientSeesVerifiedDrain(t *testing.T) {
	catatonitPath := requireUnshareUserPidNamespace(t)

	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	//nolint:gosec // test-only: fixed args re-exec the test binary itself, no attacker-controlled input
	cmd := exec.CommandContext(ctx, "unshare", "--user", "--map-current-user", "--pid", "--fork", "--mount-proc", catatonitPath, "--", os.Args[0], "-test.run=^TestHelperProcess$", "--")
	cmd.Env = append(os.Environ(), helperModeEnv+"=drain-proof-scenario")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("namespaced drain-proof scenario failed: %v\n%s", err, out)
	}
	if !bytes.Contains(out, []byte("RESULT=ok")) {
		t.Fatalf("namespaced drain-proof scenario did not report ok:\n%s", out)
	}
}
