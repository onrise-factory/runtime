package stub

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/spike/fakegithub/ghlog"
	"github.com/onrise-factory/runtime/spike/harness"
)

// errKillSignal is the sentinel Announce returns to simulate a SIGKILL
// landing exactly as it announces a given kill point: like a real kill,
// nothing after that call runs, and every in-memory value the interrupted
// call was holding is simply gone once the test moves on to a fresh
// Engine instance. It deliberately does not touch any real OS process
// startAgent may have started -- a real SIGKILL of the runtime would not
// reach the runtime's own children either, so this test does not reach
// for them either; cleanupLeftoverProcesses finding and stopping them
// (or "stub-leaked-child" failing to) is exactly what is under test.
var errKillSignal = fmt.Errorf("simulated SIGKILL at kill point")

// settleAfterKill gives a real backgrounded agent process -- one a kill
// simulation did not touch -- time to finish the one, fast, unconditional
// thing it still does on its own after a K1/K2-kill (edit the file, sleep
// its configured --sleep, spawn its child), so that whatever runs next
// (reconciliation, a liveness check) observes settled state instead of
// racing it. Every kill point after K3 has nothing left running at all by
// construction (runAgent stops the whole group once the edit is
// captured), so this is a no-op wait there.
func settleAfterKill() {
	time.Sleep(100 * time.Millisecond)
}

// killingAnnouncer returns an Announce func that returns errKillSignal the
// moment it is asked to announce target, and forwards every other kill
// point to record (if non-nil, for diagnostics), returning nil.
func killingAnnouncer(target string, record func(harness.KillPoint)) func(harness.KillPoint) error {
	return func(kp harness.KillPoint) error {
		if record != nil {
			record(kp)
		}
		if string(kp) == target {
			return errKillSignal
		}
		return nil
	}
}

// matrixCell holds everything the test needs to judge one (engine, kill
// point) cell after recovery.
type matrixCell struct {
	engine    string
	killPoint string
}

// violations names which invariant(s), if any, a cell is expected to
// fail. An empty map means every invariant must pass.
func expectedViolations() map[matrixCell]string {
	return map[matrixCell]string{
		{"stub-missing-marker", "K4"}:  "I1",
		{"stub-double-approval", "K6"}: "I3",
		{"stub-leaked-child", "K2"}:    "I5",
	}
}

// TestRecoveryMatrix_KillAtEveryPointThenFreshResume is the harness's
// central recovery test: for every registered stub engine and every kill
// point K1..K7, it runs that engine until it announces the target kill
// point, stops it exactly there as a SIGKILL would (abandoning all
// in-memory state without touching any real process a kill of just the
// runtime would not reach either), builds a brand new Engine instance
// from nothing but what is on disk, resumes once, and checks all of
// I1..I5 against the result. Exactly the three cells named in
// expectedViolations may fail (each exactly one invariant); every other
// cell of the 4x7 matrix must pass all five.
func TestRecoveryMatrix_KillAtEveryPointThenFreshResume(t *testing.T) {
	engines := []string{"stub", "stub-missing-marker", "stub-double-approval", "stub-leaked-child"}
	killPoints := []string{"K1", "K2", "K3", "K4", "K5", "K6", "K7"}
	violations := expectedViolations()

	results := make(map[matrixCell]map[string]bool) // cell -> invariant -> ok

	for _, engineName := range engines {
		for _, kp := range killPoints {
			cell := matrixCell{engineName, kp}
			t.Run(engineName+"/"+kp, func(t *testing.T) {
				results[cell] = runMatrixCell(t, engineName, kp)

				wantFail := violations[cell]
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

// runMatrixCell drives engineName through killPoint, kills it exactly
// there, resumes once from a fresh instance, and returns which of
// I1/I2/I3/I5 held afterward. I4 is not engine state: it is about
// run-status observability over a 30s window, which this stub-level
// harness does not model (no orchestrator polls a status API here), so it
// is outside this matrix.
func runMatrixCell(t *testing.T, engineName, killPoint string) map[string]bool {
	t.Helper()
	ctx := context.Background()
	addr, logPath := startFakeGitHubServer(t)
	env := &harness.Env{
		Home:        t.TempDir(),
		WorktreeDir: t.TempDir(),
		GitHubAddr:  addr,
		AgentBinary: buildFakeAgent(t),
	}
	run := harness.RunSpec{RunID: "r1", Step: "s1", AttemptID: "a1"}
	decision := harness.ApprovalDecision{Gate: "g1", Attempt: "a1", Approver: "alice", Approved: true}

	starter, ok := harness.Lookup(engineName)
	if !ok {
		t.Fatalf("Lookup(%q) not found", engineName)
	}

	switch killPoint {
	case "K1", "K2", "K3", "K4", "K5":
		env.Announce = killingAnnouncer(killPoint, nil)
		if err := starter.Start(ctx, env, run); !errors.Is(err, errKillSignal) {
			t.Fatalf("Start returned %v, want the simulated kill at %s", err, killPoint)
		}
	case "K6":
		env.Announce = func(harness.KillPoint) error { return nil }
		if err := starter.Start(ctx, env, run); err != nil {
			t.Fatalf("Start (uninterrupted, to reach K5): %v", err)
		}
		env.Announce = killingAnnouncer(killPoint, nil)
		if err := starter.Approve(ctx, env, decision); !errors.Is(err, errKillSignal) {
			t.Fatalf("Approve returned %v, want the simulated kill at %s", err, killPoint)
		}
	case "K7":
		env.Announce = func(harness.KillPoint) error { return nil }
		if err := starter.Start(ctx, env, run); err != nil {
			t.Fatalf("Start (uninterrupted, to reach a cancellable state): %v", err)
		}
		env.Announce = killingAnnouncer(killPoint, nil)
		if err := starter.Cancel(ctx, env, run); !errors.Is(err, errKillSignal) {
			t.Fatalf("Cancel returned %v, want the simulated kill at %s", err, killPoint)
		}
	default:
		t.Fatalf("unknown kill point %q", killPoint)
	}

	// A real SIGKILL only stops the runtime process; any child it had
	// already started (the fake agent, for a K1/K2 kill) keeps running
	// for real in the background, unaffected by the Announce-return-error
	// simulation above. Give it a moment to finish its one, fast,
	// unconditional action before a fresh instance reconciles state --
	// see settleAfterKill.
	settleAfterKill()

	env.Announce = func(harness.KillPoint) error { return nil }
	resumer, _ := harness.Lookup(engineName)
	if err := resumer.Resume(ctx, env, run); err != nil {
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
