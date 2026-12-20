package pipeline

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/csfs"
	"github.com/onrise-factory/runtime/internal/github"
	"github.com/onrise-factory/runtime/internal/procs"
	"github.com/onrise-factory/runtime/internal/worktree"
)

type promptAgent struct{ inputs []core.StepInput }

func (a *promptAgent) Run(_ context.Context, input core.StepInput, _ func(procs.Identity)) (core.StepResult, error) {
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
	e := &compositeExecutor{options: Options{Agent: agent, Worktrees: manager, GitHub: &githubSpy{}}, factory: csfs.Factory{Pipeline: csfs.Pipeline{Stages: []csfs.Stage{{Prompt: "first"}, {Prompt: "second"}}}}, runID: "run1", attempt: core.Attempt{ID: "attempt1"}}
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
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...) //nolint:gosec // all arguments come from this test's temporary repository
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
	cmd := exec.Command("git", "init", "--bare", "-q", bare) //nolint:gosec // bare is a path in this test's temp directory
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

func (a *editingAgent) Run(_ context.Context, input core.StepInput, _ func(procs.Identity)) (core.StepResult, error) {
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
	e := &compositeExecutor{options: Options{Worktrees: manager, Agent: agent, GitHub: &githubSpy{}}, factory: csfs.Factory{Pipeline: csfs.Pipeline{Stages: []csfs.Stage{{Name: "one", Prompt: "first"}, {Name: "two", Prompt: "second"}}}}, runID: "run1", attempt: core.Attempt{ID: "attempt1"}}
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

type recordingGitHub struct {
	pushes   []string
	prs      []github.PullRequest
	comments []string
}

func (g *recordingGitHub) Push(ctx context.Context, dir, branch, expected string) error {
	g.pushes = append(g.pushes, expected)
	cmd := exec.CommandContext(ctx, "git", "-C", dir, "push", "--force-with-lease=refs/heads/"+branch+":"+expected, "origin", branch+":"+branch) //nolint:gosec // test-owned repository and branch
	if out, err := cmd.CombinedOutput(); err != nil {
		return errors.New(string(out))
	}
	return nil
}

func (g *recordingGitHub) OpenDraftPR(_ context.Context, _, _, head, _, _, _ string) (github.PullRequest, error) {
	for _, pr := range g.prs {
		if pr.Head == head {
			return pr, nil
		}
	}
	pr := github.PullRequest{Number: 1, Head: head, Draft: true, State: "open"}
	g.prs = append(g.prs, pr)
	return pr, nil
}

func (g *recordingGitHub) PostComment(_ context.Context, _, _ string, _ int, run, step, attempt, body string) (github.Comment, bool, error) {
	marker := github.Marker(run, step, attempt)
	for i, comment := range g.comments {
		if strings.Contains(comment, marker) {
			return github.Comment{ID: int64(i + 1), Body: comment}, false, nil
		}
	}
	comment := marker + "\n" + body
	g.comments = append(g.comments, comment)
	return github.Comment{ID: int64(len(g.comments)), Body: comment}, true, nil
}

func TestExecutor_PushAndEnsureDraftPROnce(t *testing.T) {
	home, bare, manager := repoFixture(t)
	gh := &recordingGitHub{}
	e := &compositeExecutor{options: Options{Worktrees: manager, Agent: &editingAgent{edit: true}, GitHub: gh, Owner: "o", Repo: "r", BaseBranch: "main", PRTitle: "title"}, factory: csfs.Factory{Pipeline: csfs.Pipeline{Stages: []csfs.Stage{{Name: "one", Prompt: "first"}}}}, runID: "run1", attempt: core.Attempt{ID: "attempt1"}}
	workDir := filepath.Join(home, "worktrees", "run1")
	for range 2 {
		result, err := e.Run(context.Background(), core.StepInput{WorkDir: workDir})
		if err != nil || result.Status != core.StepSucceeded {
			t.Fatalf("result = %+v, %v", result, err)
		}
	}
	if len(gh.pushes) != 1 || gh.pushes[0] != strings.Repeat("0", 40) {
		t.Fatalf("leases = %v", gh.pushes)
	}
	if len(gh.prs) != 1 || !gh.prs[0].Draft || gh.prs[0].Head != "onrise/run1" {
		t.Fatalf("PRs = %+v", gh.prs)
	}
	if got := gitTest(t, bare, "rev-parse", "refs/heads/onrise/run1"); got != gitTest(t, workDir, "rev-parse", "HEAD") {
		t.Fatalf("remote ref = %s", got)
	}
	gitTest(t, workDir, "commit", "--allow-empty", "-m", "different tip")
	if err := gh.Push(context.Background(), workDir, "onrise/run1", strings.Repeat("0", 40)); err == nil {
		t.Fatal("stale zero-OID lease was accepted")
	}
}

type identityAgent struct {
	started chan procs.Identity
	release chan struct{}
}

func (a *identityAgent) Run(ctx context.Context, _ core.StepInput, onStart func(procs.Identity)) (core.StepResult, error) {
	cmd := exec.CommandContext(ctx, "sleep", "30") //nolint:gosec // fixed test command
	h, err := procs.Start(cmd)
	if err != nil {
		return core.StepResult{}, err
	}
	defer func() { _ = h.Stop(context.Background(), procs.StopOptions{}) }()
	id := h.Identity()
	onStart(id)
	a.started <- id
	<-a.release
	return core.StepResult{Status: core.StepFailed}, nil
}

func TestExecutor_AgentIdentityFileLifecycle(t *testing.T) {
	home, _, manager := repoFixture(t)
	agent := &identityAgent{started: make(chan procs.Identity, 1), release: make(chan struct{})}
	e := &compositeExecutor{options: Options{Home: home, Worktrees: manager, Agent: agent}, factory: csfs.Factory{Pipeline: csfs.Pipeline{Stages: []csfs.Stage{{Name: "write"}}}}, runID: "run1", attempt: core.Attempt{ID: "attempt1"}}
	done := make(chan error, 1)
	go func() {
		_, err := e.Run(context.Background(), core.StepInput{WorkDir: filepath.Join(home, "worktrees", "run1")})
		done <- err
	}()
	id := <-agent.started
	path, err := attemptFile(home, "run1", "attempt1", identitiesFile)
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(path) //nolint:gosec // path is built from validated test-owned attempt IDs
	if err != nil {
		t.Fatal(err)
	}
	ids, err := procs.LoadIdentities(file)
	_ = file.Close()
	if err != nil || len(ids) != 1 || ids[0] != id {
		t.Fatalf("identities = %+v, %v", ids, err)
	}
	close(agent.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("identity file remains: %v", err)
	}
}

type saveFailureAgent struct{}

func (saveFailureAgent) Run(ctx context.Context, _ core.StepInput, onStart func(procs.Identity)) (core.StepResult, error) {
	onStart(procs.Identity{PID: 99, StartTime: 1, GroupID: 99})
	<-ctx.Done()
	return core.StepResult{}, ctx.Err()
}
func TestExecutor_IdentitySaveFailureCancelsAgent(t *testing.T) {
	home, _, manager := repoFixture(t)
	path, err := attemptFile(home, "run1", "attempt1", identitiesFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	e := &compositeExecutor{options: Options{Home: home, Worktrees: manager, Agent: saveFailureAgent{}}, factory: csfs.Factory{Pipeline: csfs.Pipeline{Stages: []csfs.Stage{{Name: "write"}}}}, runID: "run1", attempt: core.Attempt{ID: "attempt1"}}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, err = e.Run(ctx, core.StepInput{WorkDir: filepath.Join(home, "worktrees", "run1")})
	if err == nil || ctx.Err() != nil {
		t.Fatalf("save failure did not cancel promptly: %v", err)
	}
}
