package pipeline

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/csfs"
	"github.com/onrise-factory/runtime/internal/engine"
	"github.com/onrise-factory/runtime/internal/ownership"
	"github.com/onrise-factory/runtime/internal/procs"
	"github.com/onrise-factory/runtime/internal/store/sqlite"
)

type noopExecutor struct{}

func (noopExecutor) Run(context.Context, core.StepInput) (core.StepResult, error) {
	return core.StepResult{Status: core.StepSucceeded}, nil
}

// parkManagedAttemptForTest starts attemptID exactly as a real restart
// would find it: its generation was reserved before this call (a prior
// process's own real work, modeled here with a direct write so the
// test controls the value), so Start's own real provider -- the same
// ownership.ReserveGeneration a genuine restart would call -- reports
// fresh=false, binds Managed without ever admitting it, and the step
// closure's existing guard parks the run at needs_reconcile. Returns
// once that state is durably observable.
func parkManagedAttemptForTest(t *testing.T, home string, store core.Store, runID, attemptID string, generation uint64) *engine.Engine {
	t.Helper()
	if err := os.MkdirAll(ownership.AttemptDir(home, attemptID), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ownership.GenerationFile(home, attemptID), []byte(strconv.FormatUint(generation, 10)), 0o600); err != nil { //nolint:gosec // test-only fixed path
		t.Fatal(err)
	}
	ctx := context.Background()
	eng, err := engine.Open(ctx, home, store, noopExecutor{}, engine.WithManagedGenerationProvider(
		func(_ context.Context, _ string, attempt core.Attempt) (uint64, bool, error) {
			return ownership.ReserveGeneration(home, string(attempt.ID))
		},
	))
	if err != nil {
		t.Fatal(err)
	}
	attempt := core.Attempt{ID: core.AttemptID(attemptID), StartedAt: time.Now().UTC()}
	go func() { _ = eng.Start(ctx, runID, attempt, "") }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var run core.Run
		if err := store.WithTx(ctx, func(tx core.StoreTx) error {
			var err error
			run, err = tx.GetRun(ctx, runID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if run.State == core.RunNeedsReconcile {
			return eng
		}
		if time.Now().After(deadline) {
			t.Fatal("attempt did not park at needs_reconcile")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestRecover_AutomaticallyAdmitsParkedAttemptOnRealRestart proves
// Factory #100's Definition of Done directly: a real pipeline restart,
// driven by Pipeline.Recover alone -- no test code ever calls
// ReconcileManagedAdmission or AdmitManagedAttempt itself -- admits a
// managed attempt that parked awaiting admission before the restart,
// once its own independent ownership verification (a dead helper, no
// live survivor) proves it replay-safe, and lets the parked step
// actually complete.
func TestRecover_AutomaticallyAdmitsParkedAttemptOnRealRestart(t *testing.T) {
	const attemptID = "attempt1"
	p, home, _ := recoveryFixture(t, core.RunRunning, attemptID)
	first := parkManagedAttemptForTest(t, home, p.options.Store, "run1", attemptID, 1)
	beginRunningOwnership(t, home, attemptID, deadProcess(t), deadProcess(t))
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for getRecoveryRun(t, p).State == core.RunNeedsReconcile {
		if time.Now().After(deadline) {
			t.Fatal("parked attempt never resumed via automatic Pipeline.Recover admission")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := getRecoveryRun(t, p).State; got != core.RunSucceeded {
		t.Fatalf("run state = %q, want RunSucceeded", got)
	}
}

// TestRecover_UnverifiedParkedAttemptStaysReconcileOnRealRestart proves
// the fail-closed half of the same automatic wiring: a live helper
// (attempt1's own dedicated launch parent, so it may still be
// mid-cleanup on its own) means Pipeline.Recover's own automatic check
// never admits, and the restart leaves the run exactly where it was.
func TestRecover_UnverifiedParkedAttemptStaysReconcileOnRealRestart(t *testing.T) {
	const attemptID = "attempt1"
	p, home, _ := recoveryFixture(t, core.RunRunning, attemptID)
	first := parkManagedAttemptForTest(t, home, p.options.Store, "run1", attemptID, 1)
	helper, survivor := liveProcess(t), liveProcess(t)
	beginRunningOwnership(t, home, attemptID, helper, survivor)
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}
	if !procs.IsAlive(helper.PID) || !procs.IsAlive(survivor.PID) {
		t.Fatal("a live helper's own process tree must never be signalled by recovery")
	}
	deadline := time.Now().Add(200 * time.Millisecond)
	for time.Now().Before(deadline) {
		if got := getRecoveryRun(t, p).State; got != core.RunNeedsReconcile {
			t.Fatalf("run state = %q, want RunNeedsReconcile (still parked)", got)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestReconcileManagedEngine_AdmissionChecksDerivedReachedNotNil proves
// the fix for reconcileManagedEngine's own WithRecoveryAdmissionCheck
// closure directly, bypassing Recover's own outer sweep (whose
// anyGovernedAttemptForcesReconcile already independently re-derives
// and would otherwise mask this exact closure's own behavior): the
// closure used to call ReconcileManagedAdmission with a nil reached
// set, no matter what attemptID's own recorded progress actually proved
// it reached. attemptID's own last known step (stage 1's commit) proves
// both stage 0's and stage 1's own run_agent already ran, but only
// stage 0's launch evidence exists -- a nil reached set derives an
// empty, vacuously-satisfied required set and would have wrongly
// admitted it (nothing left to find missing, so noopExecutor's Start
// would run to RunSucceeded); deriving reached from attemptID's own
// progress instead must still force it to stay parked.
func TestReconcileManagedEngine_AdmissionChecksDerivedReachedNotNil(t *testing.T) {
	const attemptID = "attempt1"
	p, home, _ := recoveryFixture(t, core.RunRunning, attemptID)
	first := parkManagedAttemptForTest(t, home, p.options.Store, "run1", attemptID, 1)
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	// Stage 0's own run_agent launch independently verifies safe (dead
	// processes); stage 1's own launch evidence is missing entirely --
	// simulating a crash after stage 0's commit but before stage 1's
	// launch was ever durably recorded.
	dir, err := ownership.LaunchDir(home, attemptID, "0/run_agent")
	if err != nil {
		t.Fatal(err)
	}
	id, err := ownership.LaunchID(attemptID, "0/run_agent")
	if err != nil {
		t.Fatal(err)
	}
	beginRunningOwnershipAt(t, dir, id, deadProcess(t), deadProcess(t))
	if err := writeStep(home, "run1", attemptID, interruptedStep{Stage: "write", Kind: core.StepCommit, StepID: "1/commit", Status: stepNeedsReconcile}); err != nil {
		t.Fatal(err)
	}

	if err := p.reconcileManagedEngine(context.Background(), recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(200 * time.Millisecond)
	for time.Now().Before(deadline) {
		if got := getRecoveryRun(t, p).State; got != core.RunNeedsReconcile {
			t.Fatalf("run state = %q, want %q (stage 1's own missing launch evidence must still block admission)", got, core.RunNeedsReconcile)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// blockingAttemptFixture builds a RunRunning run with one recorded
// attempt and a Pipeline whose Agent blocks until released, so a test
// can pause attemptID's own real, engine-driven execution exactly
// where a genuine crash would leave it: admitted, its run_agent step
// already written stepInProgress, run.State still RunRunning -- never
// reached needs_reconcile, unlike parkManagedAttemptForTest's own
// non-fresh-bind scenario.
func blockingAttemptFixture(t *testing.T, attemptID string) (p *Pipeline, home string, agent *blockingAgent) {
	t.Helper()
	ctx := context.Background()
	home, _, manager := repoFixture(t)
	store, err := sqlite.Open(ctx, sqlite.WithRoot(home))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	base := gitTest(t, filepath.Join(home, "worktrees", "run1"), "rev-parse", "HEAD")
	if err := store.WithTx(ctx, func(tx core.StoreTx) error {
		if err := tx.CreateRun(ctx, core.Run{ID: "run1", Factory: "demo", State: core.RunQueued, CreatedAt: time.Now(), Version: 1}); err != nil {
			return err
		}
		if err := tx.RecordAttemptIntent(ctx, "run1", core.Attempt{ID: core.AttemptID(attemptID), BaseCommit: base, StartedAt: time.Now()}); err != nil {
			return err
		}
		return tx.UpdateRunState(ctx, "run1", 1, core.RunRunning)
	}); err != nil {
		t.Fatal(err)
	}
	agent = &blockingAgent{entered: make(chan core.StepInput, 1), release: make(chan struct{})}
	p, err = New(Options{Home: home, Store: store, Worktrees: manager, Agent: agent, GitHub: &githubSpy{}, Owner: "o", Repo: "r", BaseBranch: "main", PRTitle: "title", IssueNumber: 1})
	if err != nil {
		t.Fatal(err)
	}
	return p, home, agent
}

func openBlockingAttemptEngine(t *testing.T, p *Pipeline, home, attemptID string, load LoadResult) *engine.Engine {
	t.Helper()
	exec := &compositeExecutor{options: p.options, factory: load.Factory, runID: "run1", attempt: core.Attempt{ID: core.AttemptID(attemptID)}}
	eng, err := engine.Open(context.Background(), home, p.options.Store, exec, engine.WithManagedGenerationProvider(
		func(_ context.Context, _ string, attempt core.Attempt) (uint64, bool, error) {
			return ownership.ReserveGeneration(home, string(attempt.ID))
		},
	))
	if err != nil {
		t.Fatal(err)
	}
	return eng
}

// TestRecover_RunRunningGovernedAttemptResumesViaEngineNotWorktreeReset
// proves the gap this session's review flagged is closed: the most
// realistic crash -- a managed attempt admitted and genuinely mid-step
// when the process dies, so its run never reached needs_reconcile at
// all -- must resume through the engine's own real admission and
// checkpoint-replay, a single Pipeline.Recover call starting from
// RunRunning, never through the legacy StepReplaySafe worktree-reset
// path that would discard the attempt's own real progress.
func TestRecover_RunRunningGovernedAttemptResumesViaEngineNotWorktreeReset(t *testing.T) {
	const attemptID = "attempt1"
	p, home, agent := blockingAttemptFixture(t, attemptID)
	load := LoadResult{Factory: csfs.Factory{Name: "demo", Pipeline: csfs.Pipeline{Stages: []csfs.Stage{{Name: "write", Prompt: "write"}}}}}
	eng := openBlockingAttemptEngine(t, p, home, attemptID, load)
	go func() {
		_ = eng.Start(context.Background(), "run1", core.Attempt{ID: attemptID, StartedAt: time.Now().UTC()}, "")
	}()

	select {
	case <-agent.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("attempt never entered its run_agent step")
	}
	if got := getRecoveryRun(t, p).State; got != core.RunRunning {
		t.Fatalf("run state = %q, want RunRunning before recovery", got)
	}
	beginRunningOwnership(t, home, attemptID, deadProcess(t), deadProcess(t))
	if err := eng.Close(); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() { done <- p.Recover(context.Background(), load, "run1") }()

	select {
	case <-agent.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("recovery never resumed the attempt's own run_agent step via the engine")
	}
	close(agent.release)

	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Pipeline.Recover did not return")
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if got := getRecoveryRun(t, p).State; got == core.RunFailed {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("run state = %q, want RunFailed (the resumed step's own real result)", got)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// getRunState reads runID's current state directly from the store,
// independent of getRecoveryRun's own hardcoded "run1".
func getRunState(t *testing.T, store core.Store, runID string) core.RunState {
	t.Helper()
	var run core.Run
	if err := store.WithTx(context.Background(), func(tx core.StoreTx) error {
		var err error
		run, err = tx.GetRun(context.Background(), runID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return run.State
}

// TestReconcileManagedEngine_WrongRunClosureNeverMasksAnotherRunsMissingEvidence
// proves Factory #100 pass 2's blocker 2: reconcileManagedEngine's own
// WithRecoveryAdmissionCheck closure used to close over the one runID
// its caller was given and read every attempt's progress from that
// run's own path -- but this Engine's one-time Launch sweeps EVERY
// still-unadmitted managed row sharing this home's onrise.db, not only
// attempts belonging to that runID. Recovering run1 here must never
// misread run2's own attempt progress from run1's path: with the bug,
// that wrong-run lookup finds no step file at all (attempt2's real one
// lives under run2), silently deriving a vacuous, always-satisfied
// required set and wrongly admitting attempt2 despite its own real
// progress -- read from its own, correct path -- proving it reached
// run_agent launch evidence that is actually missing.
func TestReconcileManagedEngine_WrongRunClosureNeverMasksAnotherRunsMissingEvidence(t *testing.T) {
	ctx := context.Background()
	p, home, _ := recoveryFixture(t, core.RunRunning, "attempt1")

	// A second, independent run (its own factory, distinct from run1's
	// "demo") sharing the same home/store -- the realistic shape of two
	// pending runs recovered at different times, or whose attempts both
	// happen to still be PENDING in the same onrise.db when either is
	// recovered.
	if err := p.options.Store.WithTx(ctx, func(tx core.StoreTx) error {
		if err := tx.CreateRun(ctx, core.Run{ID: "run2", Factory: "other", State: core.RunQueued, CreatedAt: time.Now(), Version: 1}); err != nil {
			return err
		}
		if err := tx.RecordAttemptIntent(ctx, "run2", core.Attempt{ID: core.AttemptID("attempt2"), StartedAt: time.Now()}); err != nil {
			return err
		}
		return tx.UpdateRunState(ctx, "run2", 1, core.RunRunning)
	}); err != nil {
		t.Fatal(err)
	}

	// attempt1 (run1): no step record at all, so its own required launch
	// set is trivially empty -- admits on dead-process ownership alone,
	// same shape as TestRecover_AutomaticallyAdmitsParkedAttemptOnRealRestart.
	first1 := parkManagedAttemptForTest(t, home, p.options.Store, "run1", "attempt1", 1)
	beginRunningOwnership(t, home, "attempt1", deadProcess(t), deadProcess(t))
	if err := first1.Close(); err != nil {
		t.Fatal(err)
	}

	// attempt2 (run2): its own recorded progress (stage 1's commit)
	// proves both stage 0's and stage 1's own run_agent already ran, but
	// only stage 0's launch evidence actually exists -- missing required
	// evidence that must force reconciliation once read from run2's own,
	// correct path.
	if err := writeStep(home, "run2", "attempt2", interruptedStep{Stage: "write", Kind: core.StepCommit, StepID: "1/commit", Status: stepNeedsReconcile}); err != nil {
		t.Fatal(err)
	}
	dir, err := ownership.LaunchDir(home, "attempt2", "0/run_agent")
	if err != nil {
		t.Fatal(err)
	}
	id, err := ownership.LaunchID("attempt2", "0/run_agent")
	if err != nil {
		t.Fatal(err)
	}
	beginRunningOwnershipAt(t, dir, id, deadProcess(t), deadProcess(t))
	first2 := parkManagedAttemptForTest(t, home, p.options.Store, "run2", "attempt2", 2)
	if err := first2.Close(); err != nil {
		t.Fatal(err)
	}

	if err := p.reconcileManagedEngine(ctx, recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for getRunState(t, p.options.Store, "run1") == core.RunNeedsReconcile {
		if time.Now().After(deadline) {
			t.Fatal("attempt1 never resumed via its own, correctly-admitted recovery")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := getRunState(t, p.options.Store, "run1"); got != core.RunSucceeded {
		t.Fatalf("run1 state = %q, want %q", got, core.RunSucceeded)
	}

	// run2's attempt2 must stay parked throughout: its own missing
	// required evidence, read from its own correct path, must never be
	// masked by run1's recovery call reading the wrong path for it.
	deadline = time.Now().Add(200 * time.Millisecond)
	for time.Now().Before(deadline) {
		if got := getRunState(t, p.options.Store, "run2"); got != core.RunNeedsReconcile {
			t.Fatalf("run2 state = %q, want %q (missing required evidence must still block admission)", got, core.RunNeedsReconcile)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestReconcileManagedEngine_NeverExecutesAnotherRunsAttemptEvenWithValidEvidence
// completes Factory #100 pass 2's blocker 2 (continuation): the previous
// test proves the wrong-run-path bug could never mask another run's
// missing evidence; this one proves the deliberately separate half --
// cross-run admission is refused even when that other run's own
// evidence, read from its own correct path, verifies genuinely safe.
// Admitting it anyway would still hand its real execution to this
// call's own compositeExecutor, built from run1's factory, not run2's:
// "ensure one run cannot execute using another run's factory." run1 and
// run2 are given genuinely different factories (distinct names and
// stage lists) so that if attempt2 were ever wrongly admitted here, it
// would run under the wrong one. Recovering run2 on its own, later,
// through its own call must still succeed normally -- deferring a
// cross-run attempt must never strand it.
func TestReconcileManagedEngine_NeverExecutesAnotherRunsAttemptEvenWithValidEvidence(t *testing.T) {
	ctx := context.Background()
	p, home, manager := recoveryFixture(t, core.RunRunning, "attempt1")
	agent, ok := p.options.Agent.(*editingAgent)
	if !ok {
		t.Fatalf("options.Agent = %T, want *editingAgent", p.options.Agent)
	}
	agent.edit = true

	// run2 needs its own worktree too -- StepPrepareWorktree fails
	// closed on a missing one, same as run1's own (repoFixture's own
	// implicit "run1" worktree).
	if _, err := manager.Create(ctx, "run2", "HEAD"); err != nil {
		t.Fatal(err)
	}
	if err := p.options.Store.WithTx(ctx, func(tx core.StoreTx) error {
		if err := tx.CreateRun(ctx, core.Run{ID: "run2", Factory: "other", State: core.RunQueued, CreatedAt: time.Now(), Version: 1}); err != nil {
			return err
		}
		if err := tx.RecordAttemptIntent(ctx, "run2", core.Attempt{ID: core.AttemptID("attempt2"), StartedAt: time.Now()}); err != nil {
			return err
		}
		return tx.UpdateRunState(ctx, "run2", 1, core.RunRunning)
	}); err != nil {
		t.Fatal(err)
	}

	// Both attempts have genuinely valid evidence -- no step record at
	// all (a trivially empty required set) plus dead-process ownership,
	// same shape as TestRecover_AutomaticallyAdmitsParkedAttemptOnRealRestart
	// -- so a correct, per-run admission check would admit either one
	// independently. ownership's own paths are keyed by attemptID alone,
	// never by runID, so attempt2's evidence here is exactly as valid as
	// attempt1's.
	first1 := parkManagedAttemptForTest(t, home, p.options.Store, "run1", "attempt1", 1)
	beginRunningOwnership(t, home, "attempt1", deadProcess(t), deadProcess(t))
	if err := first1.Close(); err != nil {
		t.Fatal(err)
	}
	first2 := parkManagedAttemptForTest(t, home, p.options.Store, "run2", "attempt2", 2)
	beginRunningOwnership(t, home, "attempt2", deadProcess(t), deadProcess(t))
	if err := first2.Close(); err != nil {
		t.Fatal(err)
	}

	load1 := LoadResult{Factory: csfs.Factory{Name: "demo", Pipeline: csfs.Pipeline{Stages: []csfs.Stage{{Name: "one"}}}}}
	if err := p.reconcileManagedEngine(ctx, load1, "run1"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for getRunState(t, p.options.Store, "run1") == core.RunNeedsReconcile {
		if time.Now().After(deadline) {
			t.Fatal("attempt1 never resumed via its own, correctly-admitted recovery")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := getRunState(t, p.options.Store, "run1"); got != core.RunSucceeded {
		t.Fatalf("run1 state = %q, want %q", got, core.RunSucceeded)
	}
	callsAfterRun1 := agent.calls

	// run2's attempt2 -- its own evidence fully valid -- must still stay
	// parked: it belongs to a different run than the one this call has
	// a trustworthy factory for, and nothing ever admitted it.
	deadline = time.Now().Add(200 * time.Millisecond)
	for time.Now().Before(deadline) {
		if got := getRunState(t, p.options.Store, "run2"); got != core.RunNeedsReconcile {
			t.Fatalf("run2 state = %q, want %q (valid evidence alone must not admit a different run's attempt)", got, core.RunNeedsReconcile)
		}
		if agent.calls != callsAfterRun1 {
			t.Fatalf("agent invoked for attempt2 (calls = %d, want %d): executed under run1's own factory", agent.calls, callsAfterRun1)
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Recovering run2 on its own, later, through its own call -- with
	// its own, genuinely different factory -- must still succeed
	// normally: deferring a cross-run attempt must never strand it.
	load2 := LoadResult{Factory: csfs.Factory{Name: "other", Pipeline: csfs.Pipeline{Stages: []csfs.Stage{{Name: "two"}}}}}
	if err := p.reconcileManagedEngine(ctx, load2, "run2"); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(5 * time.Second)
	for getRunState(t, p.options.Store, "run2") == core.RunNeedsReconcile {
		if time.Now().After(deadline) {
			t.Fatal("attempt2 never resumed via its own, independent recovery")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := getRunState(t, p.options.Store, "run2"); got != core.RunSucceeded {
		t.Fatalf("run2 state = %q, want %q", got, core.RunSucceeded)
	}
	if agent.calls != callsAfterRun1+1 {
		t.Fatalf("agent calls after run2's own recovery = %d, want %d (run2's own factory, exactly once)", agent.calls, callsAfterRun1+1)
	}
}

// TestRecover_RunRunningGovernedAttemptWithLiveLeaderNeverDoubleExecutes
// proves the companion safety half: a genuinely still-active leader (no
// crash at all) must never be given a second, competing execution by
// Pipeline.Recover -- the existing ownership-verification gate this
// package already uses for the needs_reconcile path must hold for the
// RunRunning path too.
func TestRecover_RunRunningGovernedAttemptWithLiveLeaderNeverDoubleExecutes(t *testing.T) {
	const attemptID = "attempt1"
	p, home, agent := blockingAttemptFixture(t, attemptID)
	load := LoadResult{Factory: csfs.Factory{Name: "demo", Pipeline: csfs.Pipeline{Stages: []csfs.Stage{{Name: "write", Prompt: "write"}}}}}
	eng := openBlockingAttemptEngine(t, p, home, attemptID, load)
	t.Cleanup(func() { _ = eng.Close() })
	go func() {
		_ = eng.Start(context.Background(), "run1", core.Attempt{ID: attemptID, StartedAt: time.Now().UTC()}, "")
	}()

	select {
	case <-agent.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("attempt never entered its run_agent step")
	}
	helper, survivor := liveProcess(t), liveProcess(t)
	beginRunningOwnership(t, home, attemptID, helper, survivor)

	if err := p.Recover(context.Background(), load, "run1"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-agent.entered:
		t.Fatal("recovery dispatched a second execution of a still-live attempt")
	case <-time.After(200 * time.Millisecond):
	}
	if !procs.IsAlive(helper.PID) || !procs.IsAlive(survivor.PID) {
		t.Fatal("a genuinely live leader's own processes must never be signalled by recovery")
	}
	// Declining to admit a genuinely live leader correctly leaves the
	// run at needs_reconcile, deferring to that still-running attempt
	// or a later recovery pass -- not a regression this test asserts
	// on; releasing the agent here only avoids leaking the still-blocked
	// goroutine past this test's own end.
	close(agent.release)
	if got := getRecoveryRun(t, p).State; got != core.RunNeedsReconcile {
		t.Fatalf("run state = %q, want RunNeedsReconcile (deferred to the still-live leader)", got)
	}
}
