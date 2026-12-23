package engine_test

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/engine"
	"github.com/onrise-factory/runtime/internal/ownership"
	"github.com/onrise-factory/runtime/internal/store/sqlite"
)

// newAdmissionTestEngine builds a real sqlite-backed *engine.Engine, like
// newTestEngine, but also returns home -- the directory AdmitStepLaunch's
// caller must pass ownership.BindGeneration/ReadGeneration calls against,
// so a test can durably bind a generation on the exact home the engine
// itself reads from.
func newAdmissionTestEngine(t *testing.T, exec core.Executor) (*engine.Engine, core.Store, string) {
	t.Helper()
	home := t.TempDir()
	store, err := sqlite.Open(context.Background(), sqlite.WithRoot(home))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	eng, err := engine.Open(context.Background(), home, store, exec)
	if err != nil {
		t.Fatalf("engine.Open: %v", err)
	}
	t.Cleanup(func() { _ = eng.Close() })
	return eng, store, home
}

// startedAttempt starts a real attempt through eng -- so the Store's own
// attempts row genuinely exists, exactly as AdmitStepLaunch requires --
// and returns it.
func startedAttempt(t *testing.T, eng *engine.Engine, store core.Store, runID string) core.Attempt {
	t.Helper()
	run := createRun(t, store, runID)
	attempt := core.Attempt{ID: core.NewAttemptID(), BaseCommit: "deadbeef", StartedAt: time.Now().UTC()}
	if err := eng.Start(context.Background(), run.ID, attempt, ""); err != nil {
		t.Fatal(err)
	}
	return attempt
}

func TestAdmitStepLaunch_RejectsAnAttemptWithNoGenuineStoreRow(t *testing.T) {
	eng, _, _ := newAdmissionTestEngine(t, &fakeExecutor{result: core.StepResult{Status: core.StepSucceeded}})
	if _, err := eng.AdmitStepLaunch(context.Background(), "run1", "never-started", "deadbeef", "run_agent"); err == nil {
		t.Fatal("want ErrStepNotAdmitted for an attempt with no real attempts row")
	}
}

func TestAdmitStepLaunch_RejectsAMismatchedRunOrBaseCommit(t *testing.T) {
	eng, store, home := newAdmissionTestEngine(t, &fakeExecutor{result: core.StepResult{Status: core.StepSucceeded}})
	attempt := startedAttempt(t, eng, store, "run1")
	if _, err := ownership.BindGeneration(home, string(attempt.ID)); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.AdmitStepLaunch(context.Background(), "wrong-run", string(attempt.ID), attempt.BaseCommit, "run_agent"); err == nil {
		t.Fatal("want rejection for a mismatched run ID")
	}
	if _, err := eng.AdmitStepLaunch(context.Background(), "run1", string(attempt.ID), "wrong-commit", "run_agent"); err == nil {
		t.Fatal("want rejection for a mismatched base commit")
	}
}

func TestAdmitStepLaunch_RejectsAnUnboundGenerationWithoutMintingOne(t *testing.T) {
	eng, store, home := newAdmissionTestEngine(t, &fakeExecutor{result: core.StepResult{Status: core.StepSucceeded}})
	attempt := startedAttempt(t, eng, store, "run1")

	if _, err := eng.AdmitStepLaunch(context.Background(), "run1", string(attempt.ID), attempt.BaseCommit, "run_agent"); err == nil {
		t.Fatal("want rejection for an unbound generation")
	}
	if _, statErr := os.Stat(ownership.GenerationFile(home, string(attempt.ID))); !os.IsNotExist(statErr) {
		t.Fatalf("AdmitStepLaunch minted a generation as a side effect: stat err = %v", statErr)
	}
}

func TestAdmitStepLaunch_RejectsANonCanonicalStep(t *testing.T) {
	eng, store, home := newAdmissionTestEngine(t, &fakeExecutor{result: core.StepResult{Status: core.StepSucceeded}})
	attempt := startedAttempt(t, eng, store, "run1")
	if _, err := ownership.BindGeneration(home, string(attempt.ID)); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.AdmitStepLaunch(context.Background(), "run1", string(attempt.ID), attempt.BaseCommit, "99/not_a_real_step"); err == nil {
		t.Fatal("want rejection for a step this attempt never declared")
	}
}

func TestAdmitStepLaunch_RejectsAStepAlreadyLaunched(t *testing.T) {
	eng, store, home := newAdmissionTestEngine(t, &fakeExecutor{result: core.StepResult{Status: core.StepSucceeded}})
	attempt := startedAttempt(t, eng, store, "run1")
	if _, err := ownership.BindGeneration(home, string(attempt.ID)); err != nil {
		t.Fatal(err)
	}
	launchDir, err := ownership.LaunchDir(home, string(attempt.ID), "run_agent")
	if err != nil {
		t.Fatal(err)
	}
	if err := ownership.EnsureDir(home, launchDir); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.AdmitStepLaunch(context.Background(), "run1", string(attempt.ID), attempt.BaseCommit, "run_agent"); err == nil {
		t.Fatal("want rejection once a launch directory for this step already exists")
	}
}

func TestAdmitStepLaunch_SucceedsAndReturnsTheDurableGeneration(t *testing.T) {
	eng, store, home := newAdmissionTestEngine(t, &fakeExecutor{result: core.StepResult{Status: core.StepSucceeded}})
	attempt := startedAttempt(t, eng, store, "run1")
	bound, err := ownership.BindGeneration(home, string(attempt.ID))
	if err != nil {
		t.Fatal(err)
	}
	generation, err := eng.AdmitStepLaunch(context.Background(), "run1", string(attempt.ID), attempt.BaseCommit, "run_agent")
	if err != nil {
		t.Fatalf("AdmitStepLaunch: %v", err)
	}
	if generation != bound {
		t.Fatalf("generation = %d, want %d", generation, bound)
	}
}
