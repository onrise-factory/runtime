package engine_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/engine"
	"github.com/onrise-factory/runtime/internal/ownership"
	"github.com/onrise-factory/runtime/internal/store/sqlite"
)

// dispatchProbe is a core.Executor whose Run calls probe with the exact
// ctx the engine dispatched, carrying this attempt's live dispatch
// token, so a test can call AdmitStepLaunch from inside genuine
// engine-authorized execution, not an unrelated context. eng, home and
// store are filled in by newDispatchedAttempt before Start calls Run.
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
// {"0/run_agent", "1/run_agent"}); defaults to the single-step name.
func (p *dispatchProbe) ManagedLaunchSteps() []string {
	if len(p.steps) == 0 {
		return []string{"run_agent"}
	}
	return p.steps
}

// newDispatchedAttempt opens an engine around probe, binds a
// generation, and starts it behind an approval gate so probe.Run gets
// a genuine dispatch ctx before Start returns. wrap, if given,
// decorates the real store -- shared setup for the race-window tests
// below, which act the instant the one Store transaction returns.
func newDispatchedAttempt(t *testing.T, probe *dispatchProbe, wrap ...func(core.Store) core.Store) (home string, attempt core.Attempt) {
	t.Helper()
	home = t.TempDir()
	var store core.Store
	store, err := sqlite.Open(context.Background(), sqlite.WithRoot(home))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	if len(wrap) == 1 {
		store = wrap[0](store)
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

// TestAdmitStepLaunch_RejectsAnUnrelatedContext: public IDs plus an
// independently read generation, called from context.Background() --
// not the engine's own dispatch -- must never be admitted.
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

// TestAdmitStepLaunch_SucceedsFromInsideTheEnginesOwnDispatch: called
// with core.Executor.Run's own ctx, admission succeeds.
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

// TestAdmitStepLaunch_RejectsAStaleTokenAfterTheStepReturned: a ctx
// from a dispatch that already returned no longer admits.
func TestAdmitStepLaunch_RejectsAStaleTokenAfterTheStepReturned(t *testing.T) {
	var captured context.Context
	probe := &dispatchProbe{probe: func(ctx context.Context, _ core.StepInput) { captured = ctx }}
	_, attempt := newDispatchedAttempt(t, probe)
	if _, err := probe.eng.AdmitStepLaunch(captured, "run1", string(attempt.ID), "deadbeef", "run_agent"); err == nil {
		t.Fatal("want rejection for a stale token from a step that already returned")
	}
}

// TestAdmitStepLaunch_RejectsSubstitutedIDsOnAGenuineToken: a live
// token never extends to a different run, attempt or step.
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

// TestAdmitStepLaunch_RejectsATokenFromADifferentEngineInstance: a
// token live on one Engine never admits through another, same IDs.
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

// TestAdmitStepLaunch_RejectsATerminalRun: even with a live token, a
// run moved to a terminal state (cancelled mid-dispatch) is refused.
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

// TestAdmitStepLaunch_RejectsAnUnboundGeneration: a dispatched attempt
// whose generation was never bound is still refused.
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
	// No ownership.BindGeneration: this attempt's generation stays unbound.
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

// TestAdmitStepLaunch_RejectsAStepOutOfTurn: a live token binds only
// to the attempt, not one step, so 1/run_agent while 0/run_agent has
// not launched must deny, writing nothing for either step.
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

// writeGenuineCompletionRecord drives a real ownership.Lock through
// Reserved->Launching->Running->Complete (no process spawned) for
// real, Lock.Read-verifiable Phase==ownership.Complete evidence tied
// to this generation. Record.Attempt is the launch's own identity
// (its directory's basename), never the business attempt ID.
func writeGenuineCompletionRecord(t *testing.T, home, attemptID, step string, generation uint64) {
	t.Helper()
	dir, err := ownership.LaunchDir(home, attemptID, step)
	if err != nil {
		t.Fatal(err)
	}
	if err := ownership.EnsureDir(home, dir); err != nil {
		t.Fatal(err)
	}
	lock, err := ownership.Acquire(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Close() }()
	r := ownership.Record{Attempt: filepath.Base(dir), Generation: generation, Nonce: "n", HelperPID: 1, HelperStart: 1}
	if err := lock.Begin(r); err != nil {
		t.Fatal(err)
	}
	r.AgentPID = 1
	if err := lock.Running(r); err != nil {
		t.Fatal(err)
	}
	if err := lock.Complete(r); err != nil {
		t.Fatal(err)
	}
}

// TestAdmitStepLaunch_AllowsGenuineSuccessiveSteps proves legitimate
// multi-stage execution still works: once 0/run_agent is admitted and
// real Phase==ownership.Complete evidence exists for it, the same live
// dispatch may then be admitted for 1/run_agent, with the right
// Step()/Generation() on each.
func TestAdmitStepLaunch_AllowsGenuineSuccessiveSteps(t *testing.T) {
	var admission0, admission1 engine.Admission
	var err0, err1 error
	probe := &dispatchProbe{steps: []string{"0/run_agent", "1/run_agent"}}
	probe.probe = func(ctx context.Context, input core.StepInput) {
		generation, ok, err := ownership.ReadGeneration(probe.home, input.AttemptID)
		if err != nil || !ok {
			t.Fatalf("read generation: ok=%v err=%v", ok, err)
		}
		admission0, err0 = probe.eng.AdmitStepLaunch(ctx, input.RunID, input.AttemptID, "deadbeef", "0/run_agent")
		if err0 != nil {
			return
		}
		writeGenuineCompletionRecord(t, probe.home, input.AttemptID, "0/run_agent", generation)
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
		t.Fatalf("admitting 1/run_agent after 0/run_agent genuinely completed: %v", err1)
	}
	if admission1.Step() != "1/run_agent" {
		t.Fatalf("admission1.Step() = %q, want 1/run_agent", admission1.Step())
	}
}

// TestAdmitStepLaunch_RejectsAStepOutOfTurnDespiteWeakEvidence covers
// pass-4's two blockers on one shared harness: weak evidence at dir0
// (empty, a file, a symlink, or a still-live Running record) must not
// read as "completed," and checking it must create nothing; and a
// dangling symlink at dir1, the requested step, must not read as
// "nothing here" (Stat follows it; Lstat must not). No case may
// admit, or write, remove or replace anything at either path.
func TestAdmitStepLaunch_RejectsAStepOutOfTurnDespiteWeakEvidence(t *testing.T) {
	cases := []struct {
		name string
		// step0/step1 place a weak entry at that step's path; one per case.
		step0 func(t *testing.T, home, dir string, generation uint64)
		step1 func(t *testing.T, dir string)
	}{
		{name: "bare empty directory (EnsureDir only, no record)", step0: func(t *testing.T, home, dir string, _ uint64) {
			if err := ownership.EnsureDir(home, dir); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "regular file in place of the launch directory", step0: func(t *testing.T, _, dir string, _ uint64) {
			if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(dir, []byte("not a trusted record"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "symlink in place of the launch directory", step0: func(t *testing.T, _, dir string, _ uint64) {
			target := filepath.Join(filepath.Dir(dir), "elsewhere")
			if err := os.MkdirAll(target, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, dir); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "still-live, unresolved launch (Running, never Complete)", step0: func(t *testing.T, home, dir string, generation uint64) {
			if err := ownership.EnsureDir(home, dir); err != nil {
				t.Fatal(err)
			}
			lock, err := ownership.Acquire(context.Background(), dir)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = lock.Close() }()
			r := ownership.Record{Attempt: filepath.Base(dir), Generation: generation, Nonce: "n", HelperPID: 1, HelperStart: 1}
			if err := lock.Begin(r); err != nil {
				t.Fatal(err)
			}
			r.AgentPID = 1
			if err := lock.Running(r); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "dangling symlink at the requested step", step1: func(t *testing.T, dir string) {
			if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(filepath.Dir(dir), "never-existed"), dir); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var admitErr error
			var attemptID string
			var dir0, dir1, fp0Before, fp1Before string
			probe := &dispatchProbe{steps: []string{"0/run_agent", "1/run_agent"}}
			probe.probe = func(ctx context.Context, input core.StepInput) {
				attemptID = input.AttemptID
				generation, ok, err := ownership.ReadGeneration(probe.home, attemptID)
				if err != nil || !ok {
					t.Fatalf("read generation: ok=%v err=%v", ok, err)
				}
				dir0, err = ownership.LaunchDir(probe.home, attemptID, "0/run_agent")
				if err != nil {
					t.Fatal(err)
				}
				dir1, err = ownership.LaunchDir(probe.home, attemptID, "1/run_agent")
				if err != nil {
					t.Fatal(err)
				}
				switch {
				case c.step0 != nil:
					c.step0(t, probe.home, dir0, generation)
				case c.step1 != nil:
					writeGenuineCompletionRecord(t, probe.home, attemptID, "0/run_agent", generation)
					c.step1(t, dir1)
				}
				// Fingerprinted after setup: denial must add nothing more.
				fp0Before, fp1Before = pathFingerprint(t, dir0), pathFingerprint(t, dir1)
				_, admitErr = probe.eng.AdmitStepLaunch(ctx, input.RunID, input.AttemptID, "deadbeef", "1/run_agent")
			}
			newDispatchedAttempt(t, probe)
			if admitErr == nil {
				t.Fatalf("%s: want rejection admitting a later step without genuine prior completion evidence", c.name)
			}
			if got := pathFingerprint(t, dir0); got != fp0Before {
				t.Fatalf("%s: denial changed dir0: before=%q after=%q", c.name, fp0Before, got)
			}
			if got := pathFingerprint(t, dir1); got != fp1Before {
				t.Fatalf("%s: denial changed dir1: before=%q after=%q", c.name, fp1Before, got)
			}
		})
	}
}

// pathFingerprint describes path's exact state (absent, a file's size,
// a symlink's target, or a directory's sorted entries) so a test can
// assert a denial changed nothing there.
func pathFingerprint(t *testing.T, path string) string {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "absent"
		}
		t.Fatal(err)
	}
	switch {
	case info.Mode()&os.ModeSymlink != 0:
		target, err := os.Readlink(path)
		if err != nil {
			t.Fatal(err)
		}
		return "symlink:" + target
	case info.IsDir():
		entries, err := os.ReadDir(path)
		if err != nil {
			t.Fatal(err)
		}
		names := make([]string, len(entries))
		for i, e := range entries {
			names[i] = e.Name()
		}
		sort.Strings(names)
		return "dir:" + strings.Join(names, ",")
	default:
		return fmt.Sprintf("file:%d", info.Size())
	}
}

// storeExpireStepExecAfterTx deletes the live stepExecs entry the
// instant the one Store transaction returns, with no cancellation at
// all -- closing the gap in pass-3's liveness re-check: a step that
// genuinely returns only deletes its entry (cleanup never cancels),
// so ctx.Err()/se.ctx.Err() alone would miss it.
type storeExpireStepExecAfterTx struct {
	core.Store
	expire func()
}

func (s *storeExpireStepExecAfterTx) WithTx(ctx context.Context, fn func(core.StoreTx) error) error {
	err := s.Store.WithTx(ctx, fn)
	s.expire()
	return err
}

func TestAdmitStepLaunch_RejectsAnAdmissionWhoseDispatchEndedBeforeDecision(t *testing.T) {
	expire := func() {} // replaced once the probe knows its own attemptID
	probe := &dispatchProbe{}
	var admitErr error
	probe.probe = func(ctx context.Context, input core.StepInput) {
		expire = func() { engine.DeleteStepExecutionEntryForTest(probe.eng, input.AttemptID) }
		_, admitErr = probe.eng.AdmitStepLaunch(ctx, input.RunID, input.AttemptID, "deadbeef", "run_agent")
	}
	newDispatchedAttempt(t, probe, func(s core.Store) core.Store {
		return &storeExpireStepExecAfterTx{Store: s, expire: func() { expire() }}
	})
	if admitErr == nil {
		t.Fatal("want rejection: this attempt's dispatch ended (its stepExecs entry was deleted) before the decision point, with no explicit cancellation at all")
	}
}

// storeCancelAfterTx calls cancel the instant its own WithTx returns,
// landing a cancellation deterministically in the gap between the one
// Store transaction and the final decision.
type storeCancelAfterTx struct {
	core.Store
	cancel func()
}

func (s *storeCancelAfterTx) WithTx(ctx context.Context, fn func(core.StoreTx) error) error {
	err := s.Store.WithTx(ctx, fn)
	s.cancel() // a no-op guard until the probe assigns a real cancel (see cancel's own definition below)
	return err
}

// TestAdmitStepLaunch_RejectsASuppliedContextCancelledBeforeDecision:
// cancelling ctx right after the Store transaction returns must deny.
func TestAdmitStepLaunch_RejectsASuppliedContextCancelledBeforeDecision(t *testing.T) {
	cancel := func() {} // replaced once the probe derives the real dispatch's cancellable context
	probe := &dispatchProbe{}
	var admitErr error
	probe.probe = func(ctx context.Context, input core.StepInput) {
		liveCtx, cancelFn := context.WithCancel(ctx)
		defer cancelFn()
		cancel = cancelFn
		_, admitErr = probe.eng.AdmitStepLaunch(liveCtx, input.RunID, input.AttemptID, "deadbeef", "run_agent")
	}
	newDispatchedAttempt(t, probe, func(s core.Store) core.Store {
		return &storeCancelAfterTx{Store: s, cancel: func() { cancel() }}
	})
	if admitErr == nil {
		t.Fatal("want rejection: ctx was cancelled right after the Store transaction returned, before the decision point")
	}
}

// TestAdmitStepLaunch_RejectsADetachedContextCarryingAStaleToken: a
// context detached from the real dispatch's chain, but still carrying
// its genuine token, must deny once the real dispatch is cancelled.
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
