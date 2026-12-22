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

// catatonitPaths are the locations this package knows to look for
// catatonit, a minimal init that reaps every orphan reparented to it:
// a bare unshare --fork child is this namespace's PID 1 too, but is not
// itself an init and reaps only what this package's own code explicitly
// Waits on, leaving any other orphan a permanent zombie for the life of
// the namespace. Running the scenario under catatonit instead removes
// that as a confound entirely, rather than relying on this one
// scenario's own shape (it currently has none left to adopt by the time
// its single process exits) to avoid it.
var catatonitPaths = []string{"/usr/libexec/podman/catatonit", "/usr/bin/catatonit", "/usr/libexec/catatonit/catatonit"}

// findCatatonit returns the first existing path from catatonitPaths, or
// one found on PATH, else "".
func findCatatonit() string {
	if path, err := exec.LookPath("catatonit"); err == nil {
		return path
	}
	for _, path := range catatonitPaths {
		if _, err := os.Stat(path); err == nil {
			return path
		}
	}
	return ""
}

// requireUnshareUserPidNamespace skips the test, with an explicit
// reason, unless this environment can actually create an unprivileged
// user+PID namespace with its own /proc mount and a real init (see
// catatonitPaths) to reap it: the one real kernel or environment gap
// this package's own code has no way to work around, so the test must
// say so plainly (t.Skip) rather than quietly running a weaker check
// and calling it proof.
func requireUnshareUserPidNamespace(t *testing.T) string {
	t.Helper()
	unsharePath, err := exec.LookPath("unshare")
	if err != nil {
		t.Skipf("unshare not found: %v", err)
	}
	catatonitPath := findCatatonit()
	if catatonitPath == "" {
		t.Skipf("catatonit not found in any of %v or on PATH", catatonitPaths)
	}
	//nolint:gosec // fixed args, no attacker-controlled input
	probe := exec.Command(unsharePath, "--user", "--map-current-user", "--pid", "--fork", "--mount-proc", catatonitPath, "--", "true")
	if out, err := probe.CombinedOutput(); err != nil {
		t.Skipf("this environment cannot create an unprivileged, catatonit-reaped user+PID namespace: %v: %s", err, out)
	}
	return catatonitPath
}

// TestLifecycle_Namespaced_LeaderKilled_AdoptsAndKillsSetsidGrandchild
// is the real regression for the Factory #100 setsid-escape bug: a real
// leader killed through the normal Run/stop path, with a real setsid(2)
// grandchild still running, run only inside its own throwaway PID
// namespace rather than against this test runner's own process tree,
// with catatonit as that namespace's actual init so any process it
// adopts for any reason -- not just this one scenario's own shape --
// still gets reaped.
//
// The namespace, not this test's own cleanup, is what bounds teardown:
// catatonit is PID 1 there, so once ctx's deadline kills the whole
// command group (via the Cancel override below, not just its single
// direct child), the kernel tears down every process inside
// unconditionally -- whatever the scenario did or didn't clean up
// itself. Pass/fail comes only from runAdoptionScenario's own
// "RESULT=" line, which it derives from an explicit liveness-vs-zombie
// check independent of this package's own scanning/pidfd helpers.
func TestLifecycle_Namespaced_LeaderKilled_AdoptsAndKillsSetsidGrandchild(t *testing.T) {
	catatonitPath := requireUnshareUserPidNamespace(t)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	//nolint:gosec // test-only: fixed args re-exec the test binary itself, no attacker-controlled input
	cmd := exec.CommandContext(ctx, "unshare", "--user", "--map-current-user", "--pid", "--fork", "--mount-proc", catatonitPath, "--", os.Args[0], "-test.run=^TestHelperProcess$", "--")
	cmd.Env = append(os.Environ(), helperModeEnv+"=adopt-scenario")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("namespaced adoption scenario failed: %v\n%s", err, out)
	}
	if !bytes.Contains(out, []byte("RESULT=ok")) {
		t.Fatalf("namespaced adoption scenario did not report ok:\n%s", out)
	}
}
