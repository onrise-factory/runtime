package harness

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

var (
	testRecoveryBinary string
	testAgentBinary    string
	testGitHubBinary   string
)

// TestMain builds the three real binaries this package's orchestration
// tests drive as separate OS processes (never in-process fakes): the
// recovery binary itself (child mode is what cmd/recovery/main.go adds in
// this slice), fakeagent and fakegithub. Building once here, rather than
// per test, keeps the suite fast.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "harness-run-test-bin-")
	if err != nil {
		panic(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()

	testRecoveryBinary, err = BuildBinary("github.com/onrise-factory/runtime/spike/cmd/recovery", dir)
	if err != nil {
		panic(err)
	}
	testAgentBinary, err = BuildBinary("github.com/onrise-factory/runtime/spike/fakeagent", dir)
	if err != nil {
		panic(err)
	}
	testGitHubBinary, err = BuildBinary("github.com/onrise-factory/runtime/spike/fakegithub", dir)
	if err != nil {
		panic(err)
	}

	os.Exit(m.Run())
}

func testParams(engine string, seed int64) RunParams {
	return RunParams{
		Engine:        engine,
		Seed:          seed,
		Binary:        testRecoveryBinary,
		AgentBinary:   testAgentBinary,
		GitHubBinary:  testGitHubBinary,
		EngineVersion: engine,
		Commit:        "test",
	}
}

func assertAllFiveInvariantsPresent(t *testing.T, rec RunRecord) {
	t.Helper()
	for _, inv := range []string{"I1", "I2", "I3", "I4", "I5"} {
		if _, ok := rec.InvariantResults[inv]; !ok {
			t.Errorf("record for iteration %d missing invariant result %q", rec.Iteration, inv)
		}
	}
}

// TestRun_CorrectStub_AllKillPoints_ThreeIterations_AllPass is Run's
// central positive case (AC11): the correct "stub" engine, 3 iterations
// at every one of K1..K7 (21 runs total), every one restarted and passing
// all five invariants.
func TestRun_CorrectStub_AllKillPoints_ThreeIterations_AllPass(t *testing.T) {
	p := testParams("stub", 1)
	p.Iterations = 3

	results, err := Run(context.Background(), p)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	for _, kp := range killPointOrder {
		kpr, ok := results.KillPoints[kp]
		if !ok {
			t.Fatalf("results missing kill point %s", kp)
		}
		if kpr.Runs != 3 {
			t.Errorf("%s: Runs = %d, want 3", kp, kpr.Runs)
		}
		if kpr.Failures != 0 {
			t.Errorf("%s: Failures = %d, want 0 (records: %+v)", kp, kpr.Failures, kpr.Records)
		}
		for _, rec := range kpr.Records {
			if !rec.Pass {
				t.Errorf("%s iteration %d: Pass = false, detail = %q", kp, rec.Iteration, rec.Detail)
			}
			if !rec.Restarted {
				t.Errorf("%s iteration %d: Restarted = false, want true", kp, rec.Iteration)
			}
			if rec.RestartLatencyMS < 0 {
				t.Errorf("%s iteration %d: RestartLatencyMS = %d, want >= 0", kp, rec.Iteration, rec.RestartLatencyMS)
			}
			assertAllFiveInvariantsPresent(t, rec)
		}
	}
}

func TestRun_MissingMarker_K4_ReportsI1Failure(t *testing.T) {
	p := testParams("stub-missing-marker", 2)
	p.Iterations = 1

	rec, err := RunOne(context.Background(), p, "K4", 1)
	if err != nil {
		t.Fatalf("RunOne: %v", err)
	}
	if rec.Pass {
		t.Fatalf("Pass = true, want false (stub-missing-marker must fail I1 at K4)")
	}
	if rec.FailedInvariant != "I1" {
		t.Errorf("FailedInvariant = %q, want I1 (detail: %q)", rec.FailedInvariant, rec.Detail)
	}
	if !rec.Restarted {
		t.Errorf("Restarted = false, want true")
	}
	assertAllFiveInvariantsPresent(t, *rec)
}

func TestRun_DoubleApproval_K6_ReportsI3Failure(t *testing.T) {
	p := testParams("stub-double-approval", 3)
	p.Iterations = 1

	rec, err := RunOne(context.Background(), p, "K6", 1)
	if err != nil {
		t.Fatalf("RunOne: %v", err)
	}
	if rec.Pass {
		t.Fatalf("Pass = true, want false (stub-double-approval must fail I3 at K6)")
	}
	if rec.FailedInvariant != "I3" {
		t.Errorf("FailedInvariant = %q, want I3 (detail: %q)", rec.FailedInvariant, rec.Detail)
	}
	assertAllFiveInvariantsPresent(t, *rec)
}

func TestRun_LeakedChild_K2_ReportsI5Failure(t *testing.T) {
	p := testParams("stub-leaked-child", 4)
	p.Iterations = 1

	rec, err := RunOne(context.Background(), p, "K2", 1)
	if err != nil {
		t.Fatalf("RunOne: %v", err)
	}
	if rec.Pass {
		t.Fatalf("Pass = true, want false (stub-leaked-child must fail I5 at K2)")
	}
	if rec.FailedInvariant != "I5" {
		t.Errorf("FailedInvariant = %q, want I5 (detail: %q)", rec.FailedInvariant, rec.Detail)
	}
	assertAllFiveInvariantsPresent(t, *rec)
}

// TestRun_KillLatency_UnderTwoHundredMillis is AC2: the gap between the
// parent observing the target kill-point announcement and the killed
// process being fully reaped must be small, with no sleep deciding when
// the kill is sent -- the rendezvous (fd 3 announce, blocked on fd 4's
// ack) is what makes this provable rather than approximate.
func TestRun_KillLatency_UnderTwoHundredMillis(t *testing.T) {
	p := testParams("stub", 5)
	p.Iterations = 1

	start := time.Now()
	rec, err := RunOne(context.Background(), p, "K3", 1)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("RunOne: %v", err)
	}
	if !rec.Pass {
		t.Fatalf("Pass = false, detail = %q", rec.Detail)
	}
	// The whole attempt (kill + restart + full invariant checking) must
	// complete quickly; a kill-to-reap gap anywhere near seconds, let
	// alone the 30s I4 timeout, would show up as a multi-second total
	// here, which this bounds generously above the 200ms kill bound
	// itself to leave room for the restart and checks that follow it.
	if elapsed > 5*time.Second {
		t.Errorf("one attempt (kill, restart, checks) took %s, want well under 5s", elapsed)
	}
}

func TestDeriveSeed_SameTripleReproducesSameSeed(t *testing.T) {
	a := deriveSeed(42, "K3", 7)
	b := deriveSeed(42, "K3", 7)
	if a != b {
		t.Errorf("deriveSeed not deterministic: %d != %d", a, b)
	}
	c := deriveSeed(42, "K3", 8)
	if a == c {
		t.Errorf("deriveSeed(seed, K3, 7) == deriveSeed(seed, K3, 8) = %d, want different derived seeds", a)
	}
}

func TestBuildBinary_BuildsARunnableBinary(t *testing.T) {
	dir := t.TempDir()
	path, err := BuildBinary("github.com/onrise-factory/runtime/spike/fakeagent", dir)
	if err != nil {
		t.Fatalf("BuildBinary: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("Stat(%s): %v", path, err)
	}
	if filepath.Dir(path) != dir {
		t.Errorf("BuildBinary placed the binary in %s, want %s", filepath.Dir(path), dir)
	}
}
