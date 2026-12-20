package srt

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"text/template"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/csfs"
	"github.com/onrise-factory/runtime/internal/csfs/templates"
	"github.com/onrise-factory/runtime/internal/executor/host"
	"github.com/onrise-factory/runtime/internal/github"
	"github.com/onrise-factory/runtime/internal/pipeline"
	"github.com/onrise-factory/runtime/internal/procs"
	"github.com/onrise-factory/runtime/internal/store/sqlite"
	"github.com/onrise-factory/runtime/internal/worktree"
)

func sampleFixture(t *testing.T) (string, string, csfs.Factory) {
	t.Helper()
	home, work := realHome(t)
	for _, entry := range templates.Files {
		data, err := templates.FS.ReadFile(entry.Src)
		if err != nil {
			t.Fatal(err)
		}
		if entry.Dest == "software-factory.yaml" {
			parsed, err := template.New("sample").Parse(string(data))
			if err != nil {
				t.Fatal(err)
			}
			var rendered bytes.Buffer
			err = parsed.Execute(&rendered, struct {
				Owner, Name string
				FromOrigin  bool
			}{"fixture", "sample", true})
			if err != nil {
				t.Fatal(err)
			}
			data = rendered.Bytes()
		}
		target := filepath.Join(work, entry.Dest)
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	git := func(args ...string) {
		cmd := exec.Command("git", args...) //nolint:gosec // fixed test-owned git commands
		cmd.Dir = work
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	git("init")
	git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "add", ".")
	git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-m", "fixture")
	factory, validation, unsupported, err := csfs.Load(work, home)
	if err != nil || len(validation) > 0 || len(unsupported) > 0 {
		t.Fatalf("sample load: %v, %v, %v", err, validation, unsupported)
	}
	return home, work, factory
}

func TestSampleFactory_LoadsDraftAndReview(t *testing.T) {
	_, _, factory := sampleFixture(t)
	if factory.Name != "sample-factory" {
		t.Fatalf("factory name: %q", factory.Name)
	}
	if len(factory.Pipeline.Stages) != 2 {
		t.Fatalf("stage count: %d", len(factory.Pipeline.Stages))
	}
	if factory.Pipeline.Stages[0].Name != "draft" || factory.Pipeline.Stages[1].Name != "review" {
		t.Fatalf("stage order: %v", factory.Pipeline.Stages)
	}
	for _, stage := range factory.Pipeline.Stages {
		if strings.TrimSpace(stage.Prompt) == "" {
			t.Fatalf("empty %s prompt", stage.Name)
		}
	}
}

type sampleGitHub struct {
	comments int
	prs      int
}

type sampleAgent struct{ core.Executor }

func (a sampleAgent) Run(ctx context.Context, input core.StepInput, _ func(procs.Identity)) (core.StepResult, error) {
	return a.Executor.Run(ctx, input)
}

func (*sampleGitHub) Push(ctx context.Context, dir, branch, _ string) error {
	cmd := exec.CommandContext(ctx, "git", "-C", dir, "push", "origin", branch+":"+branch) //nolint:gosec // disposable local origin
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("local push: %v: %s", err, out)
	}
	return nil
}
func (g *sampleGitHub) OpenDraftPR(context.Context, string, string, string, string, string, string) (github.PullRequest, error) {
	g.prs++
	return github.PullRequest{Number: 1, Draft: true, State: "open"}, nil
}
func (g *sampleGitHub) PostComment(context.Context, string, string, int, string, string, string, string) (github.Comment, bool, error) {
	g.comments++
	return github.Comment{}, true, nil
}

func TestSampleFactoryClaudeSmoke(t *testing.T) {
	if os.Getenv("ONRISE_REAL_CLAUDE_SMOKE") != "1" {
		t.Skip("manual real Claude smoke requires ONRISE_REAL_CLAUDE_SMOKE=1")
	}
	requireRealSRT(t)
	home, source, factory := sampleFixture(t)
	origin := filepath.Join(t.TempDir(), "origin.git")
	if out, err := exec.Command("git", "init", "--bare", origin).CombinedOutput(); err != nil { //nolint:gosec // disposable local origin
		t.Fatalf("local origin: %v: %s", err, out)
	}
	for _, args := range [][]string{{"-C", source, "remote", "add", "origin", origin}, {"-C", source, "push", "origin", "HEAD:main"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil { //nolint:gosec // fixed commands and disposable local paths
			t.Fatalf("local git %v: %v: %s", args, err, out)
		}
	}
	manager, err := worktree.New(source, worktree.WithRoot(home))
	if err != nil {
		t.Fatal(err)
	}
	store, err := sqlite.Open(context.Background(), sqlite.WithRoot(home))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	claude, err := exec.LookPath("claude")
	if err != nil {
		t.Fatal("real Claude Code CLI missing")
	}
	version, err := exec.Command("claude", "--version").Output()
	if err != nil {
		t.Fatal(err)
	}
	srtVersion, err := exec.Command("srt", "--version").Output()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("invocation: go test ./internal/executor/srt -run TestSampleFactoryClaudeSmoke -count=1 -v; srt=%s claude=%s", strings.TrimSpace(string(srtVersion)), strings.TrimSpace(string(version)))
	executor, err := New(&realBlobs{values: map[string]string{}}, home, []string{"api.anthropic.com"}, host.WithClaudePath(claude), host.WithTimeout(5*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	gh := &sampleGitHub{}
	pipe, err := pipeline.New(pipeline.Options{Home: home, Store: store, Worktrees: manager, Agent: sampleAgent{executor}, GitHub: gh, Owner: "fixture", Repo: "sample", BaseBranch: "main", PRTitle: "sample", IssueNumber: 1})
	if err != nil {
		t.Fatal(err)
	}
	factory.Pipeline.Stages[0].Prompt += "\nTask: Create a short README.md in this local repository describing the sample factory. Do not use GitHub or push.\n"
	factory.Pipeline.Stages[1].Prompt += "\nTask: Review README.md and append a short review note to it. Do not use GitHub or push.\n"
	ctx, cancel := context.WithTimeout(context.Background(), 11*time.Minute)
	defer cancel()
	result, err := pipe.Run(ctx, pipeline.LoadResult{Factory: factory}, "sample", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if result.Run.State != core.RunSucceeded {
		t.Fatalf("sample run state: %s reason %s", result.Run.State, result.Reason)
	}
	if gh.prs != 1 || gh.comments != 2 {
		t.Fatalf("sample effects: PRs %d comments %d", gh.prs, gh.comments)
	}
	work := filepath.Join(home, "worktrees", "sample")
	if _, err := os.Stat(filepath.Join(work, "README.md")); err != nil {
		t.Fatalf("sample output missing: %v", err)
	}
	log, err := exec.Command("git", "-C", work, "log", "--format=%s", "-2").Output() //nolint:gosec // disposable worktree path
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(log), "draft") || !strings.Contains(string(log), "review") {
		t.Fatalf("stage commits missing: %s", log)
	}
	t.Log("sample run: succeeded; draft and review commits present")
}
