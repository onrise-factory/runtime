package pipeline

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/csfs"
	"github.com/onrise-factory/runtime/internal/worktree"
)

type promptAgent struct{ inputs []core.StepInput }

func (a *promptAgent) Run(_ context.Context, input core.StepInput) (core.StepResult, error) {
	a.inputs = append(a.inputs, input)
	if err := os.WriteFile(filepath.Join(input.WorkDir, "edit-"+strings.ReplaceAll(input.StepID, "/", "-")), []byte(input.Prompt), 0o600); err != nil {
		return core.StepResult{}, err
	}
	return core.StepResult{Status: core.StepSucceeded}, nil
}

func TestExecutor_ProcessesStagesInOrder(t *testing.T) {
	wantKinds := []core.StepKind{core.StepPrepareWorktree, core.StepRunAgent, core.StepCommit, core.StepPush, core.StepEnsureDraftPR, core.StepPostStatus}
	if !reflect.DeepEqual(stageSteps, wantKinds) {
		t.Fatalf("step order = %v", stageSteps)
	}
	for _, kind := range stageSteps {
		label, ok := kind.Label()
		if !ok || label != core.StepReplaySafe {
			t.Fatalf("undeclared step kind %q", kind)
		}
		if _, ok := core.StepLabels[kind]; !ok {
			t.Fatalf("step kind %q absent from labels", kind)
		}
	}
	agent := &promptAgent{}
	home, _, manager := repoFixture(t)
	e := &compositeExecutor{options: Options{Agent: agent, Worktrees: manager}, factory: csfs.Factory{Pipeline: csfs.Pipeline{Stages: []csfs.Stage{{Prompt: "first"}, {Prompt: "second"}}}}, runID: "run1", attempt: core.Attempt{ID: "attempt1"}}
	result, err := e.Run(context.Background(), core.StepInput{WorkDir: filepath.Join(home, "worktrees", "run1")})
	if err != nil || result.Status != core.StepSucceeded {
		t.Fatalf("result = %+v, %v", result, err)
	}
	if len(agent.inputs) != 2 {
		t.Fatalf("agent calls = %d", len(agent.inputs))
	}
	for i, want := range []string{"first", "second"} {
		input := agent.inputs[i]
		if input.Prompt != want || input.StepID != string(rune('0'+i))+"/run_agent" || input.RunID != "run1" || input.AttemptID != "attempt1" || input.Kind != core.StepRunAgent || len(input.Args) != 0 {
			t.Fatalf("input %d = %+v", i, input)
		}
	}
}

func gitTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func repoFixture(t *testing.T) (string, string, *worktree.Manager) {
	t.Helper()
	root := t.TempDir()
	source := filepath.Join(root, "source")
	home := filepath.Join(root, "home")
	if err := os.Mkdir(source, 0o700); err != nil {
		t.Fatal(err)
	}
	gitTest(t, source, "init", "-q")
	gitTest(t, source, "config", "user.name", "Pipeline Test")
	gitTest(t, source, "config", "user.email", "pipeline@example.test")
	gitTest(t, source, "commit", "--allow-empty", "-m", "base")
	bare := filepath.Join(root, "origin.git")
	cmd := exec.Command("git", "init", "--bare", "-q", bare)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init bare: %v: %s", err, out)
	}
	gitTest(t, source, "remote", "add", "origin", bare)
	m, err := worktree.New(source, worktree.WithRoot(home))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Create(context.Background(), "run1", "HEAD"); err != nil {
		t.Fatal(err)
	}
	return home, bare, m
}

type editingAgent struct {
	calls int
	edit  bool
}

func (a *editingAgent) Run(_ context.Context, input core.StepInput) (core.StepResult, error) {
	a.calls++
	if a.edit {
		if err := os.WriteFile(filepath.Join(input.WorkDir, "edit-"+strings.ReplaceAll(input.StepID, "/", "-")), []byte(input.Prompt), 0o600); err != nil {
			return core.StepResult{}, err
		}
	}
	return core.StepResult{Status: core.StepSucceeded}, nil
}

func TestExecutor_CommitOncePerStage(t *testing.T) {
	home, _, manager := repoFixture(t)
	agent := &editingAgent{edit: true}
	e := &compositeExecutor{options: Options{Worktrees: manager, Agent: agent}, factory: csfs.Factory{Pipeline: csfs.Pipeline{Stages: []csfs.Stage{{Name: "one", Prompt: "first"}, {Name: "two", Prompt: "second"}}}}, runID: "run1", attempt: core.Attempt{ID: "attempt1"}}
	workDir := filepath.Join(home, "worktrees", "run1")
	for range 2 {
		result, err := e.Run(context.Background(), core.StepInput{WorkDir: workDir})
		if err != nil || result.Status != core.StepSucceeded {
			t.Fatalf("result = %+v, %v, reason %q", result, err, e.reason)
		}
	}
	if agent.calls != 2 {
		t.Fatalf("agent calls = %d", agent.calls)
	}
	log := gitTest(t, workDir, "log", "--format=%B", "HEAD")
	if strings.Count(log, "Onrise-Attempt: attempt1") != 2 || strings.Count(log, "Onrise-Stage: ") != 2 {
		t.Fatalf("commit log = %q", log)
	}
	if got := gitTest(t, workDir, "rev-list", "--count", "HEAD"); got != "3" {
		t.Fatalf("commit count = %s", got)
	}
}

func TestExecutor_AgentWithoutChangesFails(t *testing.T) {
	home, _, manager := repoFixture(t)
	e := &compositeExecutor{options: Options{Worktrees: manager, Agent: &editingAgent{}}, factory: csfs.Factory{Pipeline: csfs.Pipeline{Stages: []csfs.Stage{{Prompt: "nothing"}}}}, runID: "run1", attempt: core.Attempt{ID: "attempt1"}}
	result, err := e.Run(context.Background(), core.StepInput{WorkDir: filepath.Join(home, "worktrees", "run1")})
	if err != nil || result.Status != core.StepFailed || e.reason != "agent produced no changes" {
		t.Fatalf("result = %+v, %v, reason = %q", result, err, e.reason)
	}
}
