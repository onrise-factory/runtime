package stub

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"testing"

	"github.com/onrise-factory/runtime/internal/testkit/fakegithub/ghlog"
	"github.com/onrise-factory/runtime/spike/harness"
)

// startHelperProcess re-execs this test binary as TestHelperProcess (see
// helper_process_test.go), configured by env, with its fd-3 and fd-4
// pipes wired up through harness.StartAnnouncingProcess: the helper's
// harness.Announcer blocks on fd 4 after every kill-point announcement,
// so the caller watching fd 3 can Ack it past every point that is not
// the one under test, then send it a real SIGKILL at the one that is,
// while it is still blocked there -- a rendezvous, not a race.
func startHelperProcess(t *testing.T, action string, env map[string]string) (*harness.AnnouncingProcess, *bytes.Buffer) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperProcess$", "--") //nolint:gosec // re-execing this test binary itself, the standard Go helper-process pattern
	cmd.Env = append(os.Environ(), envHelper+"=1", envAction+"="+action)
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	ap, err := harness.StartAnnouncingProcess(cmd)
	if err != nil {
		t.Fatalf("starting helper process (action %q): %v", action, err)
	}
	return ap, &stderr
}

// runHelperKilledAt starts a helper process performing action, reads its
// kill-point announcements through the real harness.KillReader, Acks
// every one that is not target so the helper's rendezvousing Announce
// call returns and it keeps going, and sends it a real SIGKILL the
// instant it announces target, while the helper is still blocked inside
// that same Announce call waiting for an answer -- nothing more, nothing
// less, matching exactly what a SIGKILL of a real runtime does: this
// never touches any process the helper itself may have started (the fake
// agent), only the helper. No sleep, and no race against what the helper
// does next, decides where the kill lands; the helper cannot proceed past
// announcing target until this says so.
func runHelperKilledAt(t *testing.T, action, target string, env map[string]string) {
	t.Helper()
	ap, stderr := startHelperProcess(t, action, env)

	killed := false
	for {
		ev, ok, err := ap.Events.Next()
		if err != nil {
			t.Fatalf("reading helper announcements (action %q): %v", action, err)
		}
		if !ok {
			break
		}
		if ev.KillPoint == "" {
			continue // a Status event: nothing rendezvous-blocked on it.
		}
		if ev.KillPoint == target {
			if err := ap.Kill(); err != nil {
				t.Fatalf("sending SIGKILL to helper process (action %q, target %s): %v", action, target, err)
			}
			killed = true
			break
		}
		if err := ap.Ack(); err != nil {
			t.Fatalf("acking helper process (action %q) past %s: %v", action, ev.KillPoint, err)
		}
	}
	_ = ap.Wait() // the kill makes this an expected non-nil error; nothing to assert on

	if !killed {
		t.Fatalf("helper process (action %q) exited before ever announcing %s; stderr:\n%s", action, target, stderr.String())
	}
}

// runHelperToCompletion starts a helper process performing action, Acks
// every kill-point announcement so its rendezvousing Announce calls keep
// returning, and lets it run uninterrupted to a normal, successful exit
// -- used to drive a run to a state (e.g. waiting_approval, for K6/K7)
// before a second, killed helper process exercises the actual kill point
// under test.
func runHelperToCompletion(t *testing.T, action string, env map[string]string) {
	t.Helper()
	ap, stderr := startHelperProcess(t, action, env)
	for {
		ev, ok, err := ap.Events.Next()
		if err != nil {
			t.Fatalf("reading helper announcements (action %q): %v", action, err)
		}
		if !ok {
			break
		}
		if ev.KillPoint == "" {
			continue
		}
		if err := ap.Ack(); err != nil {
			t.Fatalf("acking helper process (action %q) past %s: %v", action, ev.KillPoint, err)
		}
	}
	if err := ap.Wait(); err != nil {
		t.Fatalf("helper process (action %q) failed: %v; stderr:\n%s", action, err, stderr.String())
	}
}

// matrixCell holds everything the test needs to judge one (engine, kill
// point) cell after recovery.
type matrixCell struct {
	engine    string
	killPoint string
}

// expectedViolations names which invariant, if any, a cell is expected to
// fail. A cell absent from this map must pass every invariant.
func expectedViolations() map[matrixCell]string {
	return map[matrixCell]string{
		{"stub-missing-marker", "K4"}:  "I1",
		{"stub-double-approval", "K6"}: "I3",
		{"stub-leaked-child", "K2"}:    "I5",
	}
}

// TestRecoveryMatrix_KillAtEveryPointThenFreshResume is the harness's
// central recovery test: for every registered stub engine and every kill
// point K1..K7, it runs the engine's Start (or, for K6/K7, Approve/Cancel
// after an uninterrupted Start) in a real, separate OS process, reads its
// kill-point announcements through the real fd-3 protocol, and sends that
// process a real SIGKILL the instant it announces the target kill point
// -- never touching any process the helper itself started. It then builds
// a brand new Engine instance from nothing but what is on disk, resumes
// once, and checks I1, I2, I3 and I5 against the result. Exactly the
// three cells named in expectedViolations may fail (each exactly one
// invariant); every other cell of the 4x7 matrix must pass all four.
func TestRecoveryMatrix_KillAtEveryPointThenFreshResume(t *testing.T) {
	engines := []string{"stub", "stub-missing-marker", "stub-double-approval", "stub-leaked-child"}
	killPoints := []string{"K1", "K2", "K3", "K4", "K5", "K6", "K7"}
	violations := expectedViolations()

	results := make(map[matrixCell]map[string]bool)

	for _, engineName := range engines {
		for _, kp := range killPoints {
			cell := matrixCell{engineName, kp}
			t.Run(engineName+"/"+kp, func(t *testing.T) {
				wantFail := violations[cell]
				results[cell] = runMatrixCell(t, engineName, kp)
				for _, inv := range []string{"I1", "I2", "I3", "I5"} {
					ok := results[cell][inv]
					if inv == wantFail {
						if ok {
							t.Errorf("%s: ok = true, want false (this cell is expected to fail exactly %s)", inv, wantFail)
						}
					} else if !ok {
						t.Errorf("%s: ok = false, want true (this cell is only expected to fail %s)", inv, orNone(wantFail))
					}
				}
			})
		}
	}

	t.Run("report", func(t *testing.T) {
		reportMatrix(t, engines, killPoints, results)
	})
}

func orNone(s string) string {
	if s == "" {
		return "nothing"
	}
	return s
}

// runMatrixCell drives engineName through killPoint via a real, separate,
// really-SIGKILLed OS process, resumes from a fresh in-process Engine
// instance, and returns which of I1/I2/I3/I5 held afterward. I4 is not
// engine state: it is about run-status observability over a 30s window,
// which this stub-level harness does not model (no orchestrator polls a
// status API here), so it is outside this matrix.
func runMatrixCell(t *testing.T, engineName, killPoint string) map[string]bool {
	t.Helper()
	addr, logPath := startFakeGitHubServer(t)
	home := t.TempDir()
	worktreeDir := newWorktreeUnderHome(t, home)
	agentBinary := buildFakeAgent(t)

	// Final safety net: if this cell leaves anything genuinely running
	// (e.g. stub-leaked-child at K2, by design), make sure it does not
	// outlive the test process, regardless of what the invariant check
	// below finds.
	t.Cleanup(func() { _ = cleanupLeftoverProcesses(&harness.Env{Home: home}) })

	baseEnv := map[string]string{
		envEngine:      engineName,
		envHome:        home,
		envWorktree:    worktreeDir,
		envGitHubAddr:  addr,
		envAgentBinary: agentBinary,
		envRunID:       "r1",
		envStep:        "s1",
		envAttemptID:   "a1",
		envKillPoint:   killPoint,
	}

	switch killPoint {
	case "K1", "K2", "K3", "K4", "K5":
		runHelperKilledAt(t, "start", killPoint, baseEnv)
	case "K6":
		runHelperToCompletion(t, "start", baseEnv)
		approveEnv := map[string]string{}
		for k, v := range baseEnv {
			approveEnv[k] = v
		}
		approveEnv[envGate] = "g1"
		approveEnv[envApprover] = "alice"
		approveEnv[envApproved] = "true"
		runHelperKilledAt(t, "approve", "K6", approveEnv)
	case "K7":
		runHelperToCompletion(t, "start", baseEnv)
		runHelperKilledAt(t, "cancel", "K7", baseEnv)
	default:
		t.Fatalf("unknown kill point %q", killPoint)
	}

	env := &harness.Env{Home: home, WorktreeDir: worktreeDir, GitHubAddr: addr, AgentBinary: agentBinary}
	run := harness.RunSpec{RunID: "r1", Step: "s1", AttemptID: "a1"}
	resumer, ok := harness.Lookup(engineName)
	if !ok {
		t.Fatalf("Lookup(%q) not found", engineName)
	}
	if err := resumer.Resume(context.Background(), env, run); err != nil {
		t.Fatalf("Resume (fresh instance): %v", err)
	}

	return checkAllInvariants(t, env, logPath)
}

func checkAllInvariants(t *testing.T, env *harness.Env, logPath string) map[string]bool {
	t.Helper()
	ok := map[string]bool{}

	log, err := ghlog.Open(logPath)
	if err != nil {
		t.Fatalf("ghlog.Open: %v", err)
	}
	defer func() { _ = log.Close() }()
	i1ok, i1detail := harness.CheckI1(log)
	ok["I1"] = i1ok
	t.Logf("I1: ok=%v detail=%q", i1ok, i1detail)

	base, result, err := LoadCommits(env)
	if err != nil {
		t.Fatalf("LoadCommits: %v", err)
	}
	i2ok, i2detail := harness.CheckI2(env.WorktreeDir, base, result, false)
	ok["I2"] = i2ok
	t.Logf("I2: ok=%v detail=%q", i2ok, i2detail)

	i3ok, i3detail := harness.CheckI3(env.Home)
	ok["I3"] = i3ok
	t.Logf("I3: ok=%v detail=%q", i3ok, i3detail)

	i5ok, i5detail := harness.CheckI5(procsPath(env))
	ok["I5"] = i5ok
	t.Logf("I5: ok=%v detail=%q", i5ok, i5detail)

	return ok
}

// reportMatrix prints the full matrix once, after every cell has run, in
// the shape the task report asks for.
func reportMatrix(t *testing.T, engines, killPoints []string, results map[matrixCell]map[string]bool) {
	t.Helper()
	t.Log("recovery matrix (engine x kill point -> invariant results):")
	for _, e := range engines {
		for _, kp := range killPoints {
			r := results[matrixCell{e, kp}]
			t.Logf("  %-22s %-3s I1=%-5v I2=%-5v I3=%-5v I5=%-5v",
				e, kp, r["I1"], r["I2"], r["I3"], r["I5"])
		}
	}
}
