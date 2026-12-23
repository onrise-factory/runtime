package engine_test

import (
	"context"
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
	probe func(ctx context.Context, input core.StepInput)
}

func (p *dispatchProbe) Run(ctx context.Context, input core.StepInput) (core.StepResult, error) {
	p.probe(ctx, input)
	return core.StepResult{Status: core.StepSucceeded}, nil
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
