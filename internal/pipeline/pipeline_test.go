package pipeline

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/csfs"
	"github.com/onrise-factory/runtime/internal/github"
	"github.com/onrise-factory/runtime/internal/store/sqlite"
	"github.com/onrise-factory/runtime/internal/worktree"
	_ "modernc.org/sqlite"
)

type worktreeSpy struct{ creates int }

func (w *worktreeSpy) Create(context.Context, string, string) (string, error) {
	w.creates++
	return "0123456789012345678901234567890123456789", nil
}
func (*worktreeSpy) Status(context.Context, string) (worktree.StatusInfo, error) {
	return worktree.StatusInfo{}, nil
}
func (*worktreeSpy) Reset(context.Context, string) error { return nil }

type githubSpy struct{}

func (*githubSpy) Push(context.Context, string, string, string) error { return nil }
func (*githubSpy) OpenDraftPR(context.Context, string, string, string, string, string, string) (github.PullRequest, error) {
	return github.PullRequest{}, nil
}
func (*githubSpy) PostComment(context.Context, string, string, int, string, string, string, string) (github.Comment, bool, error) {
	return github.Comment{}, false, nil
}

type blockingAgent struct {
	entered chan core.StepInput
	release chan struct{}
}

func (a *blockingAgent) Run(_ context.Context, input core.StepInput) (core.StepResult, error) {
	a.entered <- input
	<-a.release
	return core.StepResult{Status: core.StepFailed, ExitCode: 7}, nil
}

func TestRun_RecordsIntentBeforeExecutor(t *testing.T) {
	ctx := context.Background()
	home, _, manager := repoFixture(t)
	store, err := sqlite.Open(ctx, sqlite.WithRoot(home))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	agent := &blockingAgent{entered: make(chan core.StepInput, 1), release: make(chan struct{})}
	p, err := New(Options{Home: home, Store: store, Worktrees: manager, Agent: agent, GitHub: &githubSpy{}, Owner: "o", Repo: "r", BaseBranch: "main", PRTitle: "title", IssueNumber: 1})
	if err != nil {
		t.Fatal(err)
	}
	finished := make(chan struct {
		result RunResult
		err    error
	}, 1)
	go func() {
		result, err := p.Run(ctx, LoadResult{Factory: csfs.Factory{Name: "demo", Pipeline: csfs.Pipeline{Stages: []csfs.Stage{{Name: "write", Prompt: "write"}}}}}, "run1", "HEAD")
		finished <- struct {
			result RunResult
			err    error
		}{result, err}
	}()
	var input core.StepInput
	select {
	case input = <-agent.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("executor was not entered")
	}
	if input.WorkDir != filepath.Join(home, "worktrees", "run1") {
		t.Fatalf("workdir = %q", input.WorkDir)
	}
	db, err := sql.Open("sqlite", filepath.Join(home, "onrise.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var base string
	if err := db.QueryRow("SELECT base_commit FROM attempts WHERE run_id = ?", "run1").Scan(&base); err != nil {
		t.Fatal(err)
	}
	if base != gitTest(t, filepath.Join(home, "worktrees", "run1"), "rev-parse", "HEAD") {
		t.Fatalf("base commit = %q", base)
	}
	close(agent.release)
	select {
	case got := <-finished:
		if got.err != nil {
			t.Fatal(got.err)
		}
		if got.result.Run.State != core.RunFailed || got.result.Attempt.ID == "" {
			t.Fatalf("result = %+v", got.result)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("run did not finish")
	}
}

func TestRun_RejectsLoaderProblemsBeforeCreate(t *testing.T) {
	for name, load := range map[string]LoadResult{
		"load error":  {Err: errors.New("invalid factory")},
		"diagnostics": {Errors: csfs.Errors{{Message: "invalid"}}},
		"unsupported": {Unsupported: []csfs.UnsupportedError{{Field: "x"}}},
	} {
		t.Run(name, func(t *testing.T) {
			spy := &worktreeSpy{}
			p := &Pipeline{options: Options{Worktrees: spy}}
			if _, err := p.Run(context.Background(), load, "run1", "HEAD"); err == nil {
				t.Fatal("expected loader rejection")
			}
			if spy.creates != 0 {
				t.Fatalf("Create called %d times", spy.creates)
			}
		})
	}
}
