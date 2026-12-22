//go:build linux || darwin

package engine_test

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/engine"
	"github.com/onrise-factory/runtime/internal/ownership"
)

// multiStepExecutor declares more than one managed launch step, so
// proveManagedLaunches must verify every stage's own launch evidence,
// never only steps[0].
type multiStepExecutor struct {
	steps []string
	calls atomic.Int32
}

func (e *multiStepExecutor) Run(context.Context, core.StepInput) (core.StepResult, error) {
	e.calls.Add(1)
	return core.StepResult{Status: core.StepSucceeded}, nil
}
func (e *multiStepExecutor) ManagedLaunchSteps() []string { return e.steps }

// reserveLaunchAt reserves (never launches) a real ownership.Record at
// attemptID's own launch directory for stepID, the way
// reserveOwnershipEvidence does for the single-step default -- but for
// an arbitrary step, so a multi-stage attempt's later stages can be
// set up too.
func reserveLaunchAt(t *testing.T, root, attemptID, stepID string, generation uint64) (string, ownership.Record) {
	t.Helper()
	dir, err := ownership.LaunchDir(root, attemptID, stepID)
	if err != nil {
		t.Fatalf("LaunchDir: %v", err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir launch dir: %v", err)
	}
	record := ownership.Record{Attempt: filepath.Base(dir), Generation: generation, Nonce: stepID + "-token", HelperPID: os.Getpid(), HelperStart: time.Now().Unix()}
	if err := ownership.Reserve(context.Background(), dir, record); err != nil {
		t.Fatalf("ownership.Reserve: %v", err)
	}
	return dir, record
}

func newMultiStageManaged(t *testing.T, name string) (root string, store core.Store, eng *engine.Engine, exec *multiStepExecutor, run core.Run, attempt core.Attempt, generation uint64) {
	t.Helper()
	root, store = openRootedStore(t)
	run = createRun(t, store, name)
	attempt = core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	var err error
	generation, err = ownership.BindGeneration(root, string(attempt.ID))
	if err != nil {
		t.Fatal(err)
	}
	exec = &multiStepExecutor{steps: []string{"0/run_agent", "1/run_agent"}}
	eng, err = engine.Open(context.Background(), root, store, exec)
	if err != nil {
		t.Fatalf("engine.Open: %v", err)
	}
	t.Cleanup(func() { _ = eng.Close() })
	if err := engine.BindManagedAttemptForTest(context.Background(), eng, run.ID, attempt, generation); err != nil {
		t.Fatalf("bind: %v", err)
	}
	return
}

// TestRecover_ManagedAttemptMultiStage_AllStagesProvenAdmitsAndReplays
// proves the positive half of the engine.go:527 fix: a managed attempt
// that genuinely reached its second stage, with both stages' own launch
// evidence independently provable, is admitted and replayed -- not
// rejected merely for having more than one launch directory.
func TestRecover_ManagedAttemptMultiStage_AllStagesProvenAdmitsAndReplays(t *testing.T) {
	root, store, eng, exec, run, attempt, generation := newMultiStageManaged(t, "multistage-all-proven")
	reserveLaunchAt(t, root, string(attempt.ID), "0/run_agent", generation)
	reserveLaunchAt(t, root, string(attempt.ID), "1/run_agent", generation)

	if err := eng.Recover(context.Background()); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	pollUntil(t, core.RunSucceeded, func() core.RunState { return getRun(t, store, run.ID).State })
	if n := exec.calls.Load(); n != 1 {
		t.Fatalf("executor calls = %d, want 1 (both stages' own evidence proved safe replay)", n)
	}
}

// TestRecover_ManagedAttemptMultiStage_GapInEarlierStageRejectsAdmission
// proves the earlier stage's evidence may never be assumed fine just
// because a later stage's own directory exists and is itself provable:
// a gap before the first proven stage must fail closed.
func TestRecover_ManagedAttemptMultiStage_GapInEarlierStageRejectsAdmission(t *testing.T) {
	root, store, eng, exec, run, attempt, generation := newMultiStageManaged(t, "multistage-gap")
	reserveLaunchAt(t, root, string(attempt.ID), "1/run_agent", generation)

	if err := eng.Recover(context.Background()); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if n := exec.calls.Load(); n != 0 {
		t.Fatalf("executor calls = %d, want 0 (a gap before the first proven stage must never admit)", n)
	}
	if got := getRun(t, store, run.ID).State; got != core.RunNeedsReconcile {
		t.Fatalf("run state = %q, want %q", got, core.RunNeedsReconcile)
	}
}

// TestRecover_ManagedAttemptMultiStage_OneUnprovenStageRejectsAdmission
// proves one stage's own evidence can never be overridden by another
// stage's genuine proof: stage 0 is safely Reserved, but stage 1
// crossed authorization naming an agent PID no real helper can confirm
// drained, so the whole attempt stays unproven.
func TestRecover_ManagedAttemptMultiStage_OneUnprovenStageRejectsAdmission(t *testing.T) {
	root, store, eng, exec, run, attempt, generation := newMultiStageManaged(t, "multistage-one-unproven")
	reserveLaunchAt(t, root, string(attempt.ID), "0/run_agent", generation)
	dir1, record1 := reserveLaunchAt(t, root, string(attempt.ID), "1/run_agent", generation)
	if err := ownership.Launch(context.Background(), dir1, record1, func() (int, error) { return 424242, nil }); err != nil {
		t.Fatalf("ownership.Launch: %v", err)
	}

	if err := eng.Recover(context.Background()); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if n := exec.calls.Load(); n != 0 {
		t.Fatalf("executor calls = %d, want 0 (one stage's uncertain evidence must block the whole attempt)", n)
	}
	if got := getRun(t, store, run.ID).State; got != core.RunNeedsReconcile {
		t.Fatalf("run state = %q, want %q", got, core.RunNeedsReconcile)
	}
}

// TestRecover_ManagedAttemptMultiStage_StrayLaunchDirectoryRejectsAdmission
// proves a directory naming no expected step -- same total count as a
// legitimate two-stage attempt would have -- is refused as ambiguous,
// never silently matched to whichever expected step it is read in the
// same position as.
func TestRecover_ManagedAttemptMultiStage_StrayLaunchDirectoryRejectsAdmission(t *testing.T) {
	root, store, eng, exec, run, attempt, generation := newMultiStageManaged(t, "multistage-stray")
	reserveLaunchAt(t, root, string(attempt.ID), "0/run_agent", generation)
	strayDir := filepath.Join(ownership.AttemptDir(root, string(attempt.ID)), ownership.LaunchesSubdir, "l-stray")
	if err := os.MkdirAll(strayDir, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := eng.Recover(context.Background()); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if n := exec.calls.Load(); n != 0 {
		t.Fatalf("executor calls = %d, want 0 (a directory naming no expected step must never admit)", n)
	}
	if got := getRun(t, store, run.ID).State; got != core.RunNeedsReconcile {
		t.Fatalf("run state = %q, want %q", got, core.RunNeedsReconcile)
	}
}
