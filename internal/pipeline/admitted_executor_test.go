package pipeline

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/csfs"
	"github.com/onrise-factory/runtime/internal/engine"
	"github.com/onrise-factory/runtime/internal/procs"
)

// admitCall is one recorded (*fakeAdmitter).AdmitStepLaunch invocation.
type admitCall struct{ runID, attemptID, baseCommit, step string }

// fakeAdmitter is a stepAdmitter standing in for a real *engine.Engine:
// these tests exercise compositeExecutor's own routing decision --
// whether and how it asks for, and acts on, admission -- never the
// engine's own AdmitStepLaunch logic, which internal/engine already
// covers.
type fakeAdmitter struct {
	calls  []admitCall
	errFor map[string]error
}

func (f *fakeAdmitter) AdmitStepLaunch(_ context.Context, runID, attemptID, baseCommit, step string) (engine.Admission, error) {
	f.calls = append(f.calls, admitCall{runID, attemptID, baseCommit, step})
	if err, ok := f.errFor[step]; ok {
		return engine.Admission{}, err
	}
	return engine.Admission{}, nil
}

// admittedAgent implements both Agent and AdmittedAgent: compositeExecutor
// must prefer RunAdmitted whenever both this Agent supports it and an
// admitter is wired, and must never fall back to Run in that case.
type admittedAgent struct {
	admittedCalls []core.StepInput
	ranUnadmitted bool
	edit          bool
}

func (a *admittedAgent) Run(_ context.Context, _ core.StepInput, _ func(procs.Identity)) (core.StepResult, error) {
	a.ranUnadmitted = true
	return core.StepResult{Status: core.StepSucceeded}, nil
}

func (a *admittedAgent) RunAdmitted(_ context.Context, input core.StepInput, _ engine.Admission) (core.StepResult, error) {
	a.admittedCalls = append(a.admittedCalls, input)
	if a.edit {
		if err := os.WriteFile(filepath.Join(input.WorkDir, "edit-"+strings.ReplaceAll(input.StepID, "/", "-")), []byte(input.Prompt), 0o600); err != nil {
			return core.StepResult{}, err
		}
	}
	return core.StepResult{Status: core.StepSucceeded}, nil
}

// TestExecutor_AdmittedAgent_SuccessiveStepsEachAdmittedAndRun proves
// Factory #100's pipeline-side activation: a two-stage factory, with
// both an AdmittedAgent and an admitter wired, asks AdmitStepLaunch for
// each exact canonical step in order, with this attempt's own
// runID/attemptID/baseCommit, and runs the agent through RunAdmitted --
// never the unmanaged Run path -- for both.
func TestExecutor_AdmittedAgent_SuccessiveStepsEachAdmittedAndRun(t *testing.T) {
	home, _, manager := repoFixture(t)
	agent := &admittedAgent{edit: true}
	admitter := &fakeAdmitter{}
	e := &compositeExecutor{
		options:  Options{Worktrees: manager, Agent: agent, GitHub: &githubSpy{}},
		factory:  csfs.Factory{Pipeline: csfs.Pipeline{Stages: []csfs.Stage{{Name: "one", Prompt: "first"}, {Name: "two", Prompt: "second"}}}},
		runID:    "run1",
		attempt:  core.Attempt{ID: "attempt1", BaseCommit: "base1"},
		admitter: admitter,
	}
	result, err := e.Run(context.Background(), core.StepInput{WorkDir: filepath.Join(home, "worktrees", "run1")})
	if err != nil || result.Status != core.StepSucceeded {
		t.Fatalf("result = %+v, %v, reason %q", result, err, e.reason)
	}
	if agent.ranUnadmitted {
		t.Fatal("agent's unmanaged Run was called despite an admitter and an AdmittedAgent")
	}
	wantSteps := []string{"0/run_agent", "1/run_agent"}
	if len(admitter.calls) != len(wantSteps) {
		t.Fatalf("admit calls = %+v, want %d calls", admitter.calls, len(wantSteps))
	}
	for i, step := range wantSteps {
		call := admitter.calls[i]
		if call.runID != "run1" || call.attemptID != "attempt1" || call.baseCommit != "base1" || call.step != step {
			t.Fatalf("admit call %d = %+v, want run1/attempt1/base1/%s", i, call, step)
		}
	}
	if len(agent.admittedCalls) != len(wantSteps) {
		t.Fatalf("admitted agent calls = %d, want %d", len(agent.admittedCalls), len(wantSteps))
	}
	for i, step := range wantSteps {
		if agent.admittedCalls[i].StepID != step {
			t.Fatalf("admitted call %d step = %q, want %q", i, agent.admittedCalls[i].StepID, step)
		}
	}
}

// TestExecutor_AdmittedAgent_FailsClosedWhenAdmissionDenied proves a
// denied AdmitStepLaunch call stops the whole run before the agent ever
// launches: the error is surfaced, never silently treated as success
// or routed to a fallback launch path.
func TestExecutor_AdmittedAgent_FailsClosedWhenAdmissionDenied(t *testing.T) {
	home, _, manager := repoFixture(t)
	agent := &admittedAgent{edit: true}
	sentinel := errors.New("admission denied")
	admitter := &fakeAdmitter{errFor: map[string]error{"0/run_agent": sentinel}}
	e := &compositeExecutor{
		options:  Options{Worktrees: manager, Agent: agent, GitHub: &githubSpy{}},
		factory:  csfs.Factory{Pipeline: csfs.Pipeline{Stages: []csfs.Stage{{Name: "one", Prompt: "first"}}}},
		runID:    "run1",
		attempt:  core.Attempt{ID: "attempt1", BaseCommit: "base1"},
		admitter: admitter,
	}
	_, err := e.Run(context.Background(), core.StepInput{WorkDir: filepath.Join(home, "worktrees", "run1")})
	if !errors.Is(err, sentinel) {
		t.Fatalf("Run error = %v, want it to wrap the admitter's denial", err)
	}
	if len(agent.admittedCalls) != 0 || agent.ranUnadmitted {
		t.Fatalf("agent ran despite a denied admission: admitted=%v unadmitted=%v", agent.admittedCalls, agent.ranUnadmitted)
	}
}

// TestExecutor_NonAdmittedAgent_NeverConsultsAdmitterEvenWhenWired
// proves "keep unmanaged/non-host paths intact": an Agent that does not
// implement AdmittedAgent runs exactly as it always did, through the
// unmanaged Run call, even when an admitter happens to be wired --
// compositeExecutor gates entirely on the Agent's own capability, never
// asking the admitter at all in that case.
func TestExecutor_NonAdmittedAgent_NeverConsultsAdmitterEvenWhenWired(t *testing.T) {
	home, _, manager := repoFixture(t)
	agent := &editingAgent{edit: true}
	admitter := &fakeAdmitter{errFor: map[string]error{"0/run_agent": errors.New("should never be asked")}}
	e := &compositeExecutor{
		options:  Options{Worktrees: manager, Agent: agent, GitHub: &githubSpy{}},
		factory:  csfs.Factory{Pipeline: csfs.Pipeline{Stages: []csfs.Stage{{Name: "one", Prompt: "first"}}}},
		runID:    "run1",
		attempt:  core.Attempt{ID: "attempt1", BaseCommit: "base1"},
		admitter: admitter,
	}
	result, err := e.Run(context.Background(), core.StepInput{WorkDir: filepath.Join(home, "worktrees", "run1")})
	if err != nil || result.Status != core.StepSucceeded {
		t.Fatalf("result = %+v, %v, reason %q", result, err, e.reason)
	}
	if agent.calls != 1 {
		t.Fatalf("agent calls = %d, want 1", agent.calls)
	}
	if len(admitter.calls) != 0 {
		t.Fatalf("admitter calls = %+v, want none", admitter.calls)
	}
}
