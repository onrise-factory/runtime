package pipeline

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/csfs"
	"github.com/onrise-factory/runtime/internal/engine"
	"github.com/onrise-factory/runtime/internal/procs"
	"github.com/onrise-factory/runtime/internal/store/sqlite"
)

// raceSafeEditingAgent behaves like editingAgent (executor_test.go), but
// counts calls atomically: this test polls run1's own agent call count
// from a background goroutine it never synchronizes with directly, so a
// plain int counter (fine for every other, synchronous test using
// editingAgent) would be a genuine, -race-flagged data race here.
type raceSafeEditingAgent struct {
	calls atomic.Int32
}

func (a *raceSafeEditingAgent) Run(_ context.Context, input core.StepInput, _ func(procs.Identity)) (core.StepResult, error) {
	a.calls.Add(1)
	if err := os.WriteFile(filepath.Join(input.WorkDir, "edit-"+strings.ReplaceAll(input.StepID, "/", "-")), []byte(input.Prompt), 0o600); err != nil {
		return core.StepResult{}, err
	}
	return core.StepResult{Status: core.StepSucceeded}, nil
}

// blockingStepExecutor is a direct core.Executor (not pipeline.Agent),
// for driving a legacy (unmanaged, no WithManagedGenerationProvider)
// engine.Engine straight -- the shape a pre-Gate-2 binary's own attempt
// row takes, with calls counted so a test can prove it was never
// (re-)invoked.
type blockingStepExecutor struct {
	entered chan core.StepInput
	release chan struct{}
	calls   atomic.Int32
}

func (b *blockingStepExecutor) Run(_ context.Context, input core.StepInput) (core.StepResult, error) {
	b.calls.Add(1)
	b.entered <- input
	<-b.release
	return core.StepResult{Status: core.StepSucceeded}, nil
}

// TestRun_NeverAdmitsOrExecutesForeignAttemptsSharingHome proves Factory
// #100 pass 3's blockers 1 and 2 through the real production entrypoint
// (Pipeline.Run), not only reconcileManagedEngine's own, already-tested
// recovery path: Start's own Launch (ensureLaunched) replays EVERY row
// sharing this home's onrise.db, not only the attempt run1 itself just
// started. A foreign managed-but-never-admitted attempt (run2, parked by
// an earlier crash) must never be wrongly admitted through run1's own
// WithRecoveryAdmissionCheck wiring just because it happens to be swept
// by the same Launch; a foreign legacy/unmanaged attempt (run3, mid-
// flight when an earlier process died, so its own DBOS workflow is still
// PENDING) has no admission gate at all protecting it, so only
// WithRunScope -- also now wired on Pipeline.Run's own Engine -- stops
// Launch from replaying its real step under run1's own, unrelated
// factory. run1 itself must still complete normally throughout.
func TestRun_NeverAdmitsOrExecutesForeignAttemptsSharingHome(t *testing.T) {
	ctx := context.Background()
	home, _, manager := repoFixture(t)
	store, err := sqlite.Open(ctx, sqlite.WithRoot(home))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	// run2: a managed attempt parked at needs_reconcile by an earlier
	// crash (non-fresh bind), exactly as parkManagedAttemptForTest models
	// elsewhere in this package -- never admitted by anything in this
	// test.
	if err := store.WithTx(ctx, func(tx core.StoreTx) error {
		return tx.CreateRun(ctx, core.Run{ID: "run2", Factory: "other", State: core.RunQueued, CreatedAt: time.Now(), Version: 1})
	}); err != nil {
		t.Fatal(err)
	}
	firstRun2 := parkManagedAttemptForTest(t, home, store, "run2", "attempt2", 2)
	if err := firstRun2.Close(); err != nil {
		t.Fatal(err)
	}

	// run3: a legacy (unmanaged) attempt genuinely mid-step when an
	// earlier process died -- its own DBOS workflow is still PENDING
	// (never checkpointed), the shape Launch's own internal replay picks
	// up directly, with no engine_attempts.managed marker at all to gate
	// it. It needs its own real worktree, with a real base commit, too:
	// without one, a wrongful cross-run replay would fail closed at
	// StepPrepareWorktree (missing worktree) or resetWorktreeTo (empty
	// BaseCommit) before ever reaching the agent call this test actually
	// watches -- masking the exact bug it exists to catch, same reason
	// TestReconcileManagedEngine_NeverExecutesAnotherRunsAttemptEvenWithValidEvidence
	// gives run2 its own worktree.
	base3, err := manager.Create(ctx, "run3", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.WithTx(ctx, func(tx core.StoreTx) error {
		return tx.CreateRun(ctx, core.Run{ID: "run3", Factory: "legacy", State: core.RunQueued, CreatedAt: time.Now(), Version: 1})
	}); err != nil {
		t.Fatal(err)
	}
	blocking := &blockingStepExecutor{entered: make(chan core.StepInput, 1), release: make(chan struct{})}
	legacyEng, err := engine.Open(ctx, home, store, blocking)
	if err != nil {
		t.Fatal(err)
	}
	legacyStartErr := make(chan error, 1)
	go func() {
		legacyStartErr <- legacyEng.Start(ctx, "run3", core.Attempt{ID: "attempt3", BaseCommit: base3, StartedAt: time.Now().UTC()}, "")
	}()
	select {
	case <-blocking.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("run3's own legacy attempt never entered its step")
	}
	if err := legacyEng.Close(); err != nil {
		t.Fatal(err)
	}

	// run1: the real attempt this call is actually meant to drive,
	// through Pipeline.Run itself -- no test helper bypasses it.
	agent := &raceSafeEditingAgent{}
	p, err := New(Options{Home: home, Store: store, Worktrees: manager, Agent: agent, GitHub: &githubSpy{}, Owner: "o", Repo: "r", BaseBranch: "main", PRTitle: "title", IssueNumber: 1})
	if err != nil {
		t.Fatal(err)
	}
	load := LoadResult{Factory: csfs.Factory{Name: "demo", Pipeline: csfs.Pipeline{Stages: []csfs.Stage{{Name: "one", Prompt: "p1"}}}}}
	result, err := p.Run(ctx, load, "run1", "HEAD")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.Run.State != core.RunSucceeded {
		t.Fatalf("run1 state = %q, want %q", result.Run.State, core.RunSucceeded)
	}
	if n := agent.calls.Load(); n != 1 {
		t.Fatalf("run1's own agent calls = %d, want 1 (exactly its own single stage)", n)
	}

	// run2 must stay exactly where it was: never admitted through run1's
	// own call.
	if got := getRunState(t, store, "run2"); got != core.RunNeedsReconcile {
		t.Fatalf("run2 state = %q, want %q (never admitted via run1's own Start)", got, core.RunNeedsReconcile)
	}

	// run3 must never be (re-)executed under run1's own factory: a wrong
	// execution would run through run1's OWN compositeExecutor/agent
	// (run3's own real executor, blockingStepExecutor, is unreachable --
	// its engine was already closed), never through blockingStepExecutor
	// again, so agent.calls -- never blocking.calls -- is what would
	// actually move if this bug regressed. DBOS's own internal Launch
	// replay of a foreign, still-PENDING workflow is not instantaneous
	// (confirmed separately to land anywhere from under a second up to
	// several seconds after the triggering Start/Launch call returns),
	// so this polls a generous window rather than checking once right
	// after p.Run returns -- a single immediate check would pass even
	// without WithRunScope, for the wrong reason (the replay just hadn't
	// been dispatched yet), masking the exact bug this test exists to
	// catch.
	deadline := time.Now().Add(20 * time.Second)
	for {
		if n := agent.calls.Load(); n != 1 {
			t.Fatalf("run1's own agent calls = %d, want still 1 (run3 executed under run1's own factory)", n)
		}
		if n := blocking.calls.Load(); n != 1 {
			t.Fatalf("run3's own legacy executor calls = %d, want 1 (impossible: its own engine is closed)", n)
		}
		select {
		case err := <-legacyStartErr:
			t.Fatalf("run3's own original Start call returned (err=%v): its step must still be parked, abandoned only by this process's own exit", err)
		default:
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if got := getRunState(t, store, "run3"); got != core.RunRunning {
		t.Fatalf("run3 state = %q, want unchanged %q", got, core.RunRunning)
	}
}
