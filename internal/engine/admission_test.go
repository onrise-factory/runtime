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

// dispatchProbe is a core.Executor whose Run calls probe with the exact
// ctx the engine itself dispatched -- the one carrying this attempt's
// live dispatch token -- so a test can call AdmitStepLaunch from inside
// genuine engine-authorized execution, not from an unrelated context.
// eng, home and store are filled in by newDispatchedAttempt before
// Start ever calls Run, so probe's own closure can already close over
// this exact probe value and reach them once it actually runs.
type dispatchProbe struct {
	eng   *engine.Engine
	home  string
	store core.Store
	steps []string // ManagedLaunchSteps; nil uses the engine's single-step default
	probe func(ctx context.Context, input core.StepInput)
}

func (p *dispatchProbe) Run(ctx context.Context, input core.StepInput) (core.StepResult, error) {
	p.probe(ctx, input)
	return core.StepResult{Status: core.StepSucceeded}, nil
}

// ManagedLaunchSteps lets a test declare a multi-stage attempt (e.g.
// {"0/run_agent", "1/run_agent"}), exercising a single core.Executor.Run
// invocation that may legitimately admit several canonical steps in
// turn. Defaults to the engine's own single-step name, matching every
// other test here that never sets steps.
func (p *dispatchProbe) ManagedLaunchSteps() []string {
	if len(p.steps) == 0 {
		return []string{"run_agent"}
	}
	return p.steps
}

// newDispatchedAttempt opens an engine around probe, durably binds
// attempt's generation (mirroring Pipeline.Run's own prelaunch check),
// and starts the attempt behind an approval gate so probe.Run executes
// with a genuine dispatch ctx before Start returns.
func newDispatchedAttempt(t *testing.T, probe *dispatchProbe) (home string, attempt core.Attempt) {
	t.Helper()
	home = t.TempDir()
	store, err := sqlite.Open(context.Background(), sqlite.WithRoot(home))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	eng, err := engine.Open(context.Background(), home, store, probe)
	if err != nil {
		t.Fatalf("engine.Open: %v", err)
	}
	t.Cleanup(func() { _ = eng.Close() })
	probe.eng, probe.home, probe.store = eng, home, store
	run := createRun(t, store, "run1")
	attempt = core.Attempt{ID: core.NewAttemptID(), BaseCommit: "deadbeef", StartedAt: time.Now().UTC()}
	if _, err := ownership.BindGeneration(home, string(attempt.ID)); err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(context.Background(), run.ID, attempt, "approval-gate"); err != nil {
		t.Fatal(err)
	}
	return home, attempt
}

// TestAdmitStepLaunch_RejectsAnUnrelatedContext is the mandated
// regression: a caller holding only public IDs and an independently
// read generation, calling from context.Background() -- not from
// inside the engine's own dispatch -- must never be admitted, even
// though the run is merely non-terminal (RunWaitingApproval). Before
// this fix, this exact call succeeded: non-terminal is not dispatched.
func TestAdmitStepLaunch_RejectsAnUnrelatedContext(t *testing.T) {
	probe := &dispatchProbe{probe: func(context.Context, core.StepInput) {}}
	home, attempt := newDispatchedAttempt(t, probe)
	if _, _, err := ownership.ReadGeneration(home, string(attempt.ID)); err != nil {
		t.Fatal(err)
	}
	if _, err := probe.eng.AdmitStepLaunch(context.Background(), "run1", string(attempt.ID), attempt.BaseCommit, "run_agent"); err == nil {
		t.Fatal("want rejection for admission requested outside the engine's own dispatch")
	}
}

// TestAdmitStepLaunch_SucceedsFromInsideTheEnginesOwnDispatch is the
// real positive: called with the exact ctx core.Executor.Run itself
// received, admission succeeds and returns the durable generation.
func TestAdmitStepLaunch_SucceedsFromInsideTheEnginesOwnDispatch(t *testing.T) {
	var admission engine.Admission
	var admitErr error
	probe := &dispatchProbe{}
	probe.probe = func(ctx context.Context, input core.StepInput) {
		admission, admitErr = probe.eng.AdmitStepLaunch(ctx, input.RunID, input.AttemptID, "deadbeef", "run_agent")
	}
	_, attempt := newDispatchedAttempt(t, probe)
	if admitErr != nil {
		t.Fatalf("AdmitStepLaunch from inside genuine dispatch: %v", admitErr)
	}
	if admission.Generation() == 0 {
		t.Fatalf("admitted generation = 0, want the attempt's durable value (attempt %s)", attempt.ID)
	}
}

// TestAdmitStepLaunch_RejectsAStaleTokenAfterTheStepReturned proves a
// context captured from a dispatch that has already returned -- its
// stepExecs entry deleted -- no longer admits, even reused immediately.
func TestAdmitStepLaunch_RejectsAStaleTokenAfterTheStepReturned(t *testing.T) {
	var captured context.Context
	probe := &dispatchProbe{probe: func(ctx context.Context, _ core.StepInput) { captured = ctx }}
	_, attempt := newDispatchedAttempt(t, probe)
	if _, err := probe.eng.AdmitStepLaunch(captured, "run1", string(attempt.ID), "deadbeef", "run_agent"); err == nil {
		t.Fatal("want rejection for a stale token from a step that already returned")
	}
}

// TestAdmitStepLaunch_RejectsSubstitutedIDsOnAGenuineToken proves a
// genuinely live token for one attempt's dispatch does not extend to a
// different run, attempt or step named in the same call.
func TestAdmitStepLaunch_RejectsSubstitutedIDsOnAGenuineToken(t *testing.T) {
	var results []error
	probe := &dispatchProbe{}
	probe.probe = func(ctx context.Context, input core.StepInput) {
		_, err := probe.eng.AdmitStepLaunch(ctx, "other-run", input.AttemptID, "deadbeef", "run_agent")
		results = append(results, err)
		_, err = probe.eng.AdmitStepLaunch(ctx, input.RunID, "other-attempt", "deadbeef", "run_agent")
		results = append(results, err)
		_, err = probe.eng.AdmitStepLaunch(ctx, input.RunID, input.AttemptID, "deadbeef", "other-step")
		results = append(results, err)
	}
	newDispatchedAttempt(t, probe)
	for i, err := range results {
		if err == nil {
			t.Fatalf("substitution %d wrongly admitted with an otherwise-genuine token", i)
		}
	}
}

// TestAdmitStepLaunch_RejectsATokenFromADifferentEngineInstance proves
// a token genuinely live on one Engine (one home) never admits through
// a second, unrelated Engine instance, even for identical IDs.
func TestAdmitStepLaunch_RejectsATokenFromADifferentEngineInstance(t *testing.T) {
	var captured context.Context
	probe := &dispatchProbe{probe: func(ctx context.Context, _ core.StepInput) { captured = ctx }}
	_, attempt := newDispatchedAttempt(t, probe)

	otherHome := t.TempDir()
	otherStore, err := sqlite.Open(context.Background(), sqlite.WithRoot(otherHome))
	if err != nil {
		t.Fatal(err)
	}
	otherEng, err := engine.Open(context.Background(), otherHome, otherStore, &fakeExecutor{result: core.StepResult{Status: core.StepSucceeded}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = otherEng.Close() })
	if _, err := otherEng.AdmitStepLaunch(captured, "run1", string(attempt.ID), "deadbeef", "run_agent"); err == nil {
		t.Fatal("want rejection: a token from one engine instance must not admit through another")
	}
}

func TestAdmitStepLaunch_RejectsAMismatchedRunOrBaseCommit(t *testing.T) {
	var results []error
	probe := &dispatchProbe{}
	probe.probe = func(ctx context.Context, input core.StepInput) {
		_, err := probe.eng.AdmitStepLaunch(ctx, "wrong-run", input.AttemptID, "deadbeef", "run_agent")
		results = append(results, err)
		_, err = probe.eng.AdmitStepLaunch(ctx, input.RunID, input.AttemptID, "wrong-commit", "run_agent")
		results = append(results, err)
	}
	newDispatchedAttempt(t, probe)
	for i, err := range results {
		if err == nil {
			t.Fatalf("case %d: want rejection for a mismatched run ID or base commit", i)
		}
	}
}

// TestAdmitStepLaunch_RejectsATerminalRun proves that even with a
// genuinely live dispatch token, a run that has moved to a terminal
// state (here: cancelled by a concurrent actor mid-dispatch) is refused
// -- closing the non-current/cancelled/finished gap, not just the
// foreign-step one.
func TestAdmitStepLaunch_RejectsATerminalRun(t *testing.T) {
	var admitErr error
	probe := &dispatchProbe{}
	probe.probe = func(ctx context.Context, input core.StepInput) {
		var run core.Run
		if err := probe.store.WithTx(ctx, func(tx core.StoreTx) error {
			var txErr error
			run, txErr = tx.GetRun(ctx, input.RunID)
			if txErr != nil {
				return txErr
			}
			return tx.UpdateRunState(ctx, input.RunID, run.Version, core.RunCancelled)
		}); err != nil {
			t.Fatal(err)
		}
		_, admitErr = probe.eng.AdmitStepLaunch(ctx, input.RunID, input.AttemptID, "deadbeef", "run_agent")
	}
	newDispatchedAttempt(t, probe)
	if admitErr == nil {
		t.Fatal("want rejection once the run has moved to a terminal (cancelled) state")
	}
}

func TestAdmitStepLaunch_RejectsANonCanonicalStep(t *testing.T) {
	var admitErr error
	probe := &dispatchProbe{}
	probe.probe = func(ctx context.Context, input core.StepInput) {
		_, admitErr = probe.eng.AdmitStepLaunch(ctx, input.RunID, input.AttemptID, "deadbeef", "99/not_a_real_step")
	}
	newDispatchedAttempt(t, probe)
	if admitErr == nil {
		t.Fatal("want rejection for a step this attempt never declared (a foreign step)")
	}
}

// TestAdmitStepLaunch_RejectsAnUnboundGeneration proves a genuinely
// dispatched attempt whose generation was never bound is still refused.
func TestAdmitStepLaunch_RejectsAnUnboundGeneration(t *testing.T) {
	var admitErr error
	probe := &dispatchProbe{}
	probe.probe = func(ctx context.Context, input core.StepInput) {
		_, admitErr = probe.eng.AdmitStepLaunch(ctx, input.RunID, input.AttemptID, "deadbeef", "run_agent")
	}
	home := t.TempDir()
	store, err := sqlite.Open(context.Background(), sqlite.WithRoot(home))
	if err != nil {
		t.Fatal(err)
	}
	eng, err := engine.Open(context.Background(), home, store, probe)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Close() })
	probe.eng, probe.home, probe.store = eng, home, store
	run := createRun(t, store, "run1")
	attempt := core.Attempt{ID: core.NewAttemptID(), BaseCommit: "deadbeef", StartedAt: time.Now().UTC()}
	// No ownership.BindGeneration here: the attempt dispatches genuinely,
	// but its generation stays unbound.
	if err := eng.Start(context.Background(), run.ID, attempt, "approval-gate"); err != nil {
		t.Fatal(err)
	}
	if admitErr == nil {
		t.Fatal("want rejection for an unbound generation")
	}
}

func TestAdmitStepLaunch_RejectsAStepAlreadyLaunched(t *testing.T) {
	var admitErr error
	probe := &dispatchProbe{}
	probe.probe = func(ctx context.Context, input core.StepInput) {
		launchDir, err := ownership.LaunchDir(probe.home, input.AttemptID, "run_agent")
		if err != nil {
			t.Fatal(err)
		}
		if err := ownership.EnsureDir(probe.home, launchDir); err != nil {
			t.Fatal(err)
		}
		_, admitErr = probe.eng.AdmitStepLaunch(ctx, input.RunID, input.AttemptID, "deadbeef", "run_agent")
	}
	newDispatchedAttempt(t, probe)
	if admitErr == nil {
		t.Fatal("want rejection once a launch directory for this step already exists")
	}
}

// TestAdmitStepLaunch_RejectsAStepOutOfTurn is pass-3 blocker 1's
// regression: a live dispatch token is bound only to the attempt, not
// to any one step (a single core.Executor.Run invocation may walk
// several canonical steps in turn), so asking for a later canonical
// step (1/run_agent) while an earlier one (0/run_agent) has not yet
// launched must be denied -- even though 1/run_agent is itself a
// genuine member of ManagedLaunchSteps and its own launch directory is
// still empty. The denial must not write anything: this asserts no
// launch directory exists for either step afterward.
func TestAdmitStepLaunch_RejectsAStepOutOfTurn(t *testing.T) {
	var admitErr error
	var attemptID string
	probe := &dispatchProbe{steps: []string{"0/run_agent", "1/run_agent"}}
	probe.probe = func(ctx context.Context, input core.StepInput) {
		attemptID = input.AttemptID
		_, admitErr = probe.eng.AdmitStepLaunch(ctx, input.RunID, input.AttemptID, "deadbeef", "1/run_agent")
	}
	newDispatchedAttempt(t, probe)
	if admitErr == nil {
		t.Fatal("want rejection for a canonical step requested out of turn, before the earlier step has launched")
	}
	for _, s := range probe.steps {
		dir, err := ownership.LaunchDir(probe.home, attemptID, s)
		if err != nil {
			t.Fatal(err)
		}
		if _, statErr := os.Stat(dir); statErr == nil {
			t.Fatalf("denial wrote a launch directory for %s", s)
		}
	}
}

// TestAdmitStepLaunch_AllowsGenuineSuccessiveSteps proves the fix does
// not break legitimate multi-stage execution: once 0/run_agent is
// genuinely admitted and its launch evidence exists (simulating the
// real launch that would follow), the SAME live dispatch may then be
// admitted for 1/run_agent -- proving later genuine steps stay
// possible, and that the ordering check is dynamic rather than
// hardcoding step 0 as forever "the" first step.
func TestAdmitStepLaunch_AllowsGenuineSuccessiveSteps(t *testing.T) {
	var admission0, admission1 engine.Admission
	var err0, err1 error
	probe := &dispatchProbe{steps: []string{"0/run_agent", "1/run_agent"}}
	probe.probe = func(ctx context.Context, input core.StepInput) {
		admission0, err0 = probe.eng.AdmitStepLaunch(ctx, input.RunID, input.AttemptID, "deadbeef", "0/run_agent")
		if err0 != nil {
			return
		}
		launchDir, err := ownership.LaunchDir(probe.home, input.AttemptID, "0/run_agent")
		if err != nil {
			t.Fatal(err)
		}
		if err := ownership.EnsureDir(probe.home, launchDir); err != nil {
			t.Fatal(err)
		}
		admission1, err1 = probe.eng.AdmitStepLaunch(ctx, input.RunID, input.AttemptID, "deadbeef", "1/run_agent")
	}
	newDispatchedAttempt(t, probe)
	if err0 != nil {
		t.Fatalf("admitting 0/run_agent: %v", err0)
	}
	if admission0.Step() != "0/run_agent" {
		t.Fatalf("admission0.Step() = %q, want 0/run_agent", admission0.Step())
	}
	if err1 != nil {
		t.Fatalf("admitting 1/run_agent after 0/run_agent genuinely launched: %v", err1)
	}
	if admission1.Step() != "1/run_agent" {
		t.Fatalf("admission1.Step() = %q, want 1/run_agent", admission1.Step())
	}
}

// storeCancelAfterTx wraps a real core.Store, calling cancel the
// instant its own WithTx returns -- synchronously, so a test can place
// a cancellation deterministically right after AdmitStepLaunch's one
// Store transaction (the run-liveness check), in the exact gap pass-3
// blocker 2 named: before generation/step/stat checks and the final
// decision, none of which themselves consult ctx again.
type storeCancelAfterTx struct {
	core.Store
	cancel func()
}

func (s *storeCancelAfterTx) WithTx(ctx context.Context, fn func(core.StoreTx) error) error {
	err := s.Store.WithTx(ctx, fn)
	s.cancel() // a no-op guard until the probe assigns a real cancel (see cancel's own definition below)
	return err
}

// TestAdmitStepLaunch_RejectsASuppliedContextCancelledBeforeDecision is
// pass-3 blocker 2's first half: cancelling the literal ctx argument
// deterministically right after the Store transaction returns -- the
// exact gap named ("generation/step/stat checks after Store
// transaction still permits success") -- must still deny admission,
// re-checked right at the decision point rather than only at entry or
// inside the one Store call that happens to look at ctx itself.
func TestAdmitStepLaunch_RejectsASuppliedContextCancelledBeforeDecision(t *testing.T) {
	home := t.TempDir()
	realStore, err := sqlite.Open(context.Background(), sqlite.WithRoot(home))
	if err != nil {
		t.Fatal(err)
	}
	cancel := func() {} // replaced once the probe derives the real dispatch's cancellable context
	wrapped := &storeCancelAfterTx{Store: realStore, cancel: func() { cancel() }}
	probe := &dispatchProbe{}
	var admitErr error
	probe.probe = func(ctx context.Context, input core.StepInput) {
		liveCtx, cancelFn := context.WithCancel(ctx)
		defer cancelFn()
		cancel = cancelFn
		_, admitErr = probe.eng.AdmitStepLaunch(liveCtx, input.RunID, input.AttemptID, "deadbeef", "run_agent")
	}
	eng, err := engine.Open(context.Background(), home, wrapped, probe)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Close() })
	probe.eng, probe.home, probe.store = eng, home, wrapped
	run := createRun(t, wrapped, "run1")
	attempt := core.Attempt{ID: core.NewAttemptID(), BaseCommit: "deadbeef", StartedAt: time.Now().UTC()}
	if _, err := ownership.BindGeneration(home, string(attempt.ID)); err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(context.Background(), run.ID, attempt, "approval-gate"); err != nil {
		t.Fatal(err)
	}
	if admitErr == nil {
		t.Fatal("want rejection: ctx was cancelled right after the Store transaction returned, before the decision point")
	}
}

// TestAdmitStepLaunch_RejectsADetachedContextCarryingAStaleToken is
// pass-3 blocker 2's second half: a context detached from the real
// dispatch's own cancellation chain -- so its own Err() never reports
// anything -- but still carrying that dispatch's genuine token value,
// must still be denied once the real, trusted dispatch (looked up via
// the engine's own live stepExecs entry, not the caller's ctx) has
// itself been cancelled. This defeats a caller who strips a token out
// of its real context to hide a stale or cancelled parent.
func TestAdmitStepLaunch_RejectsADetachedContextCarryingAStaleToken(t *testing.T) {
	var admitErr error
	var attempted bool
	probe := &dispatchProbe{}
	probe.probe = func(ctx context.Context, input core.StepInput) {
		token := engine.DispatchTokenValueForTest(ctx)
		detached := engine.WithDetachedDispatchTokenForTest(context.Background(), token)
		if !engine.CancelStepExecutionForTest(probe.eng, input.AttemptID) {
			t.Fatal("want a live stepExecs entry for this attempt to cancel")
		}
		attempted = true
		_, admitErr = probe.eng.AdmitStepLaunch(detached, input.RunID, input.AttemptID, "deadbeef", "run_agent")
	}
	newDispatchedAttempt(t, probe)
	if !attempted {
		t.Fatal("probe never ran")
	}
	if admitErr == nil {
		t.Fatal("want rejection: the real dispatch was cancelled, even though the detached context itself never reports it")
	}
}
