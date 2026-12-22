package pipeline

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	blobfs "github.com/onrise-factory/runtime/internal/blob/fs"
	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/csfs"
	"github.com/onrise-factory/runtime/internal/executor"
	"github.com/onrise-factory/runtime/internal/executor/host"
	"github.com/onrise-factory/runtime/internal/github"
	"github.com/onrise-factory/runtime/internal/ownership"
	"github.com/onrise-factory/runtime/internal/procs"
	"github.com/onrise-factory/runtime/internal/store/sqlite"
	"github.com/onrise-factory/runtime/internal/testkit/fakeagent"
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

func (a *blockingAgent) Run(_ context.Context, input core.StepInput, _ func(procs.Identity)) (core.StepResult, error) {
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
	defer func() { _ = store.Close() }()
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
	defer func() { _ = db.Close() }()
	var attemptID, base string
	if err := db.QueryRow("SELECT id, base_commit FROM attempts WHERE run_id = ?", "run1").Scan(&attemptID, &base); err != nil {
		t.Fatal(err)
	}
	if attemptID == "" {
		t.Fatal("attempt ID was not recorded")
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
		if got.result.Run.State != core.RunFailed || string(got.result.Attempt.ID) != attemptID {
			t.Fatalf("result = %+v", got.result)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("run did not finish")
	}
}

func newIntegrationPipeline(t *testing.T, home string, manager *worktree.Manager, agent Agent, gh GitHub) *Pipeline {
	t.Helper()
	store, err := sqlite.Open(context.Background(), sqlite.WithRoot(home))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	p, err := New(Options{Home: home, Store: store, Worktrees: manager, Agent: agent, GitHub: gh, Owner: "o", Repo: "r", BaseBranch: "main", PRTitle: "title", PRBody: "body", IssueNumber: 3})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRun_ExecutesLinearStagesAndPostsOnce(t *testing.T) {
	home, bare, manager := repoFixture(t)
	agent := &editingAgent{edit: true}
	gh := &recordingGitHub{}
	p := newIntegrationPipeline(t, home, manager, agent, gh)
	load := LoadResult{Factory: csfs.Factory{Name: "demo", Pipeline: csfs.Pipeline{Stages: []csfs.Stage{{Name: "first", Prompt: "one"}, {Name: "second", Prompt: "two"}}}}}
	result, err := p.Run(context.Background(), load, "run1", "HEAD")
	if err != nil || result.Run.State != core.RunSucceeded {
		t.Fatalf("result = %+v, %v", result, err)
	}
	dir := filepath.Join(home, "worktrees", "run1")
	log := gitTest(t, dir, "log", "--format=%B", "HEAD")
	if strings.Index(log, "Onrise-Stage: 1") > strings.Index(log, "Onrise-Stage: 0") || !strings.Contains(log, "Onrise-Stage: 0") {
		t.Fatalf("stage commits out of order: %q", log)
	}
	if gitTest(t, bare, "rev-parse", "refs/heads/onrise/run1") != gitTest(t, dir, "rev-parse", "HEAD") {
		t.Fatal("remote tip differs from local HEAD")
	}
	if len(gh.prs) != 1 || !gh.prs[0].Draft || len(gh.comments) != 2 {
		t.Fatalf("PRs = %+v, comments = %v", gh.prs, gh.comments)
	}
	for i := range 2 {
		if !strings.Contains(gh.comments[i], github.Marker("run1", string(rune('0'+i))+"/post_status_comment", string(result.Attempt.ID))) {
			t.Fatalf("comment %d = %q", i, gh.comments[i])
		}
	}
	replay := &compositeExecutor{options: p.options, factory: load.Factory, runID: "run1", attempt: result.Attempt}
	if got, err := replay.Run(context.Background(), core.StepInput{WorkDir: dir}); err != nil || got.Status != core.StepSucceeded {
		t.Fatalf("replay = %+v, %v", got, err)
	}
	if agent.calls != 2 || len(gh.prs) != 1 || len(gh.comments) != 2 || gitTest(t, dir, "rev-list", "--count", "HEAD") != "3" {
		t.Fatalf("replay duplicated effects: calls %d, PRs %d, comments %d", agent.calls, len(gh.prs), len(gh.comments))
	}
}

type failingAgent struct{ result core.StepResult }

func (a failingAgent) Run(context.Context, core.StepInput) (core.StepResult, error) {
	return a.result, nil
}

func TestRun_NonzeroExitFailsBeforePR(t *testing.T) {
	home, _, manager := repoFixture(t)
	gh := &recordingGitHub{}
	p := newIntegrationPipeline(t, home, manager, executorAdapter{failingAgent{core.StepResult{Status: core.StepFailed, ExitCode: 37}}}, gh)
	result, err := p.Run(context.Background(), LoadResult{Factory: csfs.Factory{Name: "demo", Pipeline: csfs.Pipeline{Stages: []csfs.Stage{{Name: "one"}}}}}, "run1", "HEAD")
	if err != nil || result.Run.State != core.RunFailed || !strings.Contains(result.Reason, "37") || len(gh.prs) != 0 {
		t.Fatalf("result = %+v, PRs %v, err %v", result, gh.prs, err)
	}
}

func TestRun_AgentWithoutChangesFails(t *testing.T) {
	home, _, manager := repoFixture(t)
	gh := &recordingGitHub{}
	p := newIntegrationPipeline(t, home, manager, &editingAgent{}, gh)
	result, err := p.Run(context.Background(), LoadResult{Factory: csfs.Factory{Name: "demo", Pipeline: csfs.Pipeline{Stages: []csfs.Stage{{Name: "one"}}}}}, "run1", "HEAD")
	if err != nil || result.Run.State != core.RunFailed || result.Reason != "agent produced no changes" || len(gh.prs) != 0 {
		t.Fatalf("result = %+v, PRs %v, err %v", result, gh.prs, err)
	}
}

func TestRun_HostExecutesFakeAgent(t *testing.T) {
	home, bare, manager := repoFixture(t)
	binary := filepath.Join(t.TempDir(), "fakeagent")
	cmd := exec.Command("go", "build", "-o", binary, "../testkit/fakeagent/cmd/fakeagent") //nolint:gosec // binary is a path in this test's temp directory
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build fakeagent: %v: %s", err, out)
	}
	script := filepath.Join(t.TempDir(), "script.json")
	content := `{"steps":[{"kind":"edit","path":"change.txt","content":"changed"},{"kind":"jsonl","line":{"type":"result","subtype":"success","is_error":false,"result":"ok"}}]}`
	if err := os.WriteFile(script, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	launcher := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(launcher, []byte(fmt.Sprintf("#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then echo fake-1; exit 0; fi\nexec %q \"$@\"\n", binary)), 0o700); err != nil { //nolint:gosec // this temporary launcher must be executable and contains no credential
		t.Fatal(err)
	}
	blobs, err := blobfs.New(blobfs.WithRoot(home))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = blobs.Close() })
	agent := host.New(blobs, host.WithClaudePath(launcher), host.WithEnv(append(os.Environ(), fakeagent.ScriptEnv+"="+script)))
	gh := &recordingGitHub{}
	p := newIntegrationPipeline(t, home, manager, executorAdapter{agent}, gh)
	result, err := p.Run(context.Background(), LoadResult{Factory: csfs.Factory{Name: "demo", Pipeline: csfs.Pipeline{Stages: []csfs.Stage{{Name: "write", Prompt: "write"}}}}}, "run1", "HEAD")
	if err != nil || result.Run.State != core.RunSucceeded || len(gh.prs) != 1 || len(gh.comments) != 1 {
		t.Fatalf("result = %+v, PRs %d, comments %d, err %v", result, len(gh.prs), len(gh.comments), err)
	}
	if gitTest(t, bare, "rev-parse", "refs/heads/onrise/run1") != gitTest(t, filepath.Join(home, "worktrees", "run1"), "rev-parse", "HEAD") {
		t.Fatal("fake agent commit not pushed")
	}
}

// newSelectedHostAgent runs the real production entry point --
// executor.Select(0, ...), exactly as a real caller would pick the
// host sandbox level -- then wraps its own result with this package's
// one sanctioned bridge, NewFencedHostAgent. No test ever constructs
// host.New or host.WithFencedHome directly for this: the fake claude
// launcher goes on PATH, the only lever Select itself exposes.
func newSelectedHostAgent(t *testing.T, home string, blobs core.BlobStore) FencedHostAgent {
	t.Helper()
	launcherDir := t.TempDir()
	script := "#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then echo fake-1; exit 0; fi\n" +
		"echo changed > change.txt\necho '{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":false,\"result\":\"ok\"}'\n"
	if err := os.WriteFile(filepath.Join(launcherDir, "claude"), []byte(script), 0o700); err != nil { //nolint:gosec // this temporary launcher must be executable and contains no credential
		t.Fatal(err)
	}
	t.Setenv("PATH", launcherDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	selected, err := executor.Select(0, blobs, home)
	if err != nil {
		t.Fatalf("executor.Select(0): %v", err)
	}
	hostExec, ok := selected.(*host.Executor)
	if !ok {
		t.Fatalf("executor.Select(0) returned %T, want *host.Executor", selected)
	}
	agent, err := NewFencedHostAgent(hostExec)
	if err != nil {
		t.Fatalf("NewFencedHostAgent: %v", err)
	}
	return agent
}

// TestRun_SelectedHostExecutor_UsesRealProductionBridge proves the real
// production path end to end: executor.Select(0, ...)'s own result,
// wrapped only with NewFencedHostAgent, self-admits, completes, and
// really fenced -- not a stub, and not a test-only bridge.
func TestRun_SelectedHostExecutor_UsesRealProductionBridge(t *testing.T) {
	home, _, manager := repoFixture(t)
	blobs, err := blobfs.New(blobfs.WithRoot(home))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = blobs.Close() })
	agent := newSelectedHostAgent(t, home, blobs)
	p := newIntegrationPipeline(t, home, manager, agent, &recordingGitHub{})

	result, err := p.Run(context.Background(), LoadResult{Factory: csfs.Factory{Name: "demo", Pipeline: csfs.Pipeline{Stages: []csfs.Stage{{Name: "write", Prompt: "write"}}}}}, "run1", "HEAD")
	if err != nil || result.Run.State != core.RunSucceeded {
		t.Fatalf("result = %+v, err %v", result, err)
	}

	dir, err := ownership.LaunchDir(home, string(result.Attempt.ID), "0/run_agent")
	if err != nil {
		t.Fatal(err)
	}
	lock, err := ownership.Acquire(context.Background(), dir)
	if err != nil {
		t.Fatalf("ownership.Acquire on the real fenced launch's directory: %v", err)
	}
	defer func() { _ = lock.Close() }()
	rec, err := lock.Read()
	if err != nil || rec.Generation == 0 || rec.AgentPID <= 0 || rec.Phase != ownership.RunningPhase {
		t.Fatalf("ownership record = %+v, err %v, want a bound generation, a real agent PID, phase=%q (the default host launch never fenced)", rec, err, ownership.RunningPhase)
	}
}

// TestRun_SelectedHostExecutor_SecondAttemptSharesExecutorWithoutCollision
// proves the production wiring that calls FencedHostAgent.RunManaged
// inside compositeExecutor.Run passes each attempt's own identity and
// generation directly: reusing one FencedHostAgent (and so one shared
// *host.Executor) across two separate Pipeline.Run attempts must admit
// each one on its own terms, with no state for the first attempt's
// call to collide with, starve, or be satisfied by the second's.
func TestRun_SelectedHostExecutor_SecondAttemptSharesExecutorWithoutCollision(t *testing.T) {
	home, _, manager := repoFixture(t)
	blobs, err := blobfs.New(blobfs.WithRoot(home))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = blobs.Close() })
	agent := newSelectedHostAgent(t, home, blobs)
	p := newIntegrationPipeline(t, home, manager, agent, &recordingGitHub{})
	load := LoadResult{Factory: csfs.Factory{Name: "demo", Pipeline: csfs.Pipeline{Stages: []csfs.Stage{{Name: "write", Prompt: "write"}}}}}

	first, err := p.Run(context.Background(), load, "run1", "HEAD")
	if err != nil || first.Run.State != core.RunSucceeded {
		t.Fatalf("first Run = %+v, err %v", first, err)
	}
	second, err := p.Run(context.Background(), load, "run2", "HEAD")
	if err != nil || second.Run.State != core.RunSucceeded {
		t.Fatalf("second Run = %+v, err %v; want the shared FencedHostAgent/*host.Executor to admit this distinct attempt too", second, err)
	}
	if first.Attempt.ID == second.Attempt.ID {
		t.Fatalf("two Run calls produced the same attempt ID %q", first.Attempt.ID)
	}
}

// unmanagedWrapperWithBridgeAccess is not itself a FencedHostAgent, so
// Pipeline.Run's own isFencedHost check never recognizes or routes it
// as managed -- but it still holds the real, selected bridge, and from
// inside its ordinary Run it actively tries to mint its own dispatch
// proof and hand it to the privileged RunManaged, bypassing
// compositeExecutor's own managed-only routing entirely. This is
// Factory #100's "resolve at source" regression, pass 5: it attempts
// the exact self-grant pass 4's fix still allowed -- deriving the
// real attempt's own durably bound generation via the exported
// ownership.BindGeneration, then trying to mint a dispatch proof for
// it via ownership.Bootstrap -- to prove that grant construction is
// now private to the trusted, already-admitted engine dispatch, not
// something any caller holding the real identities can still recreate
// for itself.
type unmanagedWrapperWithBridgeAccess struct {
	bridge FencedHostAgent
	home   string
	// selfGrantSucceeded records whether this wrapper's own attempt to
	// become a DispatchMinter -- via ownership.Bootstrap, the same
	// one-shot capability internal/engine's own package init claims
	// at program start, well before this method ever runs -- ever
	// got one.
	selfGrantSucceeded *bool
}

func (w unmanagedWrapperWithBridgeAccess) Run(ctx context.Context, input core.StepInput, _ func(procs.Identity)) (core.StepResult, error) {
	// A caller with exactly the "valid stored identities" a genuine
	// managed dispatch would have: the real attempt's own home and
	// attempt ID, and the real, durably bound generation anyone can
	// derive via the exported ownership.BindGeneration.
	generation, err := ownership.BindGeneration(w.home, input.AttemptID)
	if err != nil {
		return core.StepResult{}, err
	}
	minter, ok := ownership.Bootstrap()
	*w.selfGrantSucceeded = ok
	if ok {
		ctx = minter.Grant(ctx, input.AttemptID, generation)
	}
	return w.bridge.RunManaged(ctx, input)
}

// TestRun_UnmanagedWrapperWithBridgeAccess_PrivilegedEntryFailsClosed
// proves that through the real pipeline, an attempt Pipeline.Run never
// marks managed cannot reach the real fenced launch merely because its
// Agent happens to hold the genuine bridge and the real, valid stored
// identities (home, attempt ID, durably bound generation): attempting
// its own self-grant via ownership.Bootstrap fails, because
// internal/engine's own package init already claimed the one
// DispatchMinter this process ever hands out before this method could
// possibly run, so RunManaged's ctx-bound dispatch proof is absent for
// this unmanaged attempt and the call is refused before any real
// launch evidence is produced -- no subprocess, no ownership record.
// TestRun_SelectedHostExecutor_UsesRealProductionBridge (above) is the
// matching positive case: the genuinely admitted, managed route
// through the identical engine/pipeline machinery still succeeds.
func TestRun_UnmanagedWrapperWithBridgeAccess_PrivilegedEntryFailsClosed(t *testing.T) {
	home, _, manager := repoFixture(t)
	blobs, err := blobfs.New(blobfs.WithRoot(home))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = blobs.Close() })
	bridge := newSelectedHostAgent(t, home, blobs)
	var selfGrantSucceeded bool
	agent := unmanagedWrapperWithBridgeAccess{bridge: bridge, home: home, selfGrantSucceeded: &selfGrantSucceeded}
	p := newIntegrationPipeline(t, home, manager, agent, &recordingGitHub{})

	result, err := p.Run(context.Background(), LoadResult{Factory: csfs.Factory{Name: "demo", Pipeline: csfs.Pipeline{Stages: []csfs.Stage{{Name: "write", Prompt: "write"}}}}}, "run1", "HEAD")
	if err == nil {
		t.Fatalf("Run with an unmanaged wrapper holding the real bridge succeeded (result = %+v); want a fail-closed error", result)
	}
	if selfGrantSucceeded {
		t.Fatal("unmanaged wrapper's own ownership.Bootstrap call unexpectedly succeeded; the one DispatchMinter must already belong to internal/engine's package init")
	}
	entries, err := os.ReadDir(filepath.Join(home, ownership.AttemptsSubdir))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if _, statErr := os.Stat(filepath.Join(home, ownership.AttemptsSubdir, entry.Name(), ownership.LaunchesSubdir)); !os.IsNotExist(statErr) {
			t.Fatalf("privileged-entry attempt produced real fenced launch evidence under %s (stat err = %v); it must never perform a real launch", entry.Name(), statErr)
		}
	}
}

// wrappedFencedHost disguises a real fenced *host.Executor behind the
// plain core.Executor interface -- exactly the shape the removed
// pipeline.HostAgent bridge and this package's own former
// executorAdapter test helper both had. Pipeline.Run must refuse to run
// it rather than silently reach the real fenced launch unmanaged.
type wrappedFencedHost struct{ core.Executor }

func (a wrappedFencedHost) Run(ctx context.Context, input core.StepInput, _ func(procs.Identity)) (core.StepResult, error) {
	return a.Executor.Run(ctx, input)
}

// TestRun_WrappedFencedHostExecutor_FailsClosedInsteadOfRunningUnmanaged
// proves a real fenced host, reachable only by wrapping, is refused
// outright: Pipeline.Run never silently lets a genuinely fenced launch
// run under an engine it never told to self-admit it.
func TestRun_WrappedFencedHostExecutor_FailsClosedInsteadOfRunningUnmanaged(t *testing.T) {
	home, _, manager := repoFixture(t)
	blobs, err := blobfs.New(blobfs.WithRoot(home))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = blobs.Close() })
	agent := newSelectedHostAgent(t, home, blobs)
	p := newIntegrationPipeline(t, home, manager, wrappedFencedHost{agent.exec}, &recordingGitHub{})

	result, err := p.Run(context.Background(), LoadResult{Factory: csfs.Factory{Name: "demo", Pipeline: csfs.Pipeline{Stages: []csfs.Stage{{Name: "write", Prompt: "write"}}}}}, "run1", "HEAD")
	if err == nil {
		t.Fatalf("Run with a wrapped fenced host agent succeeded (result = %+v); want a fail-closed error", result)
	}
}

// lookalikeFencedAgent claims a matching FencedHome string without
// being backed by any real fenced host executor at all. Admission must
// depend on the real executor's own concrete identity, never on a
// claimed, duck-typed method any unrelated type could also implement.
type lookalikeFencedAgent struct{ home string }

func (a lookalikeFencedAgent) Run(_ context.Context, input core.StepInput, _ func(procs.Identity)) (core.StepResult, error) {
	if err := os.WriteFile(filepath.Join(input.WorkDir, "change.txt"), []byte("changed"), 0o600); err != nil {
		return core.StepResult{}, err
	}
	return core.StepResult{Status: core.StepSucceeded}, nil
}
func (a lookalikeFencedAgent) FencedHome() string { return a.home }

// TestRun_LookalikeFencedHomeAgent_RunsUnmanagedNeverAdmitted proves a
// lookalike never gets fresh-launch admission and never trips the
// fail-closed guard either: it performs no real fenced launch, so
// running it through the ordinary unmanaged path is exactly correct,
// and genuine non-host agents must keep working.
func TestRun_LookalikeFencedHomeAgent_RunsUnmanagedNeverAdmitted(t *testing.T) {
	home, _, manager := repoFixture(t)
	p := newIntegrationPipeline(t, home, manager, lookalikeFencedAgent{home: home}, &recordingGitHub{})

	result, err := p.Run(context.Background(), LoadResult{Factory: csfs.Factory{Name: "demo", Pipeline: csfs.Pipeline{Stages: []csfs.Stage{{Name: "write", Prompt: "write"}}}}}, "run1", "HEAD")
	if err != nil || result.Run.State != core.RunSucceeded {
		t.Fatalf("result = %+v, err %v", result, err)
	}
	if _, statErr := os.Stat(filepath.Join(ownership.AttemptDir(home, string(result.Attempt.ID)), ownership.LaunchesSubdir)); !os.IsNotExist(statErr) {
		t.Fatalf("lookalike agent produced real fenced launch evidence (stat err = %v); it never performed a real fenced launch", statErr)
	}
}

// TestNewFencedHostAgent_RejectsNilExecutor proves the bridge refuses a
// nil *host.Executor at construction, rather than let a zero-value or
// typed-nil wrapper panic later on Run or fencedHome.
func TestNewFencedHostAgent_RejectsNilExecutor(t *testing.T) {
	if _, err := NewFencedHostAgent(nil); err == nil {
		t.Fatal("NewFencedHostAgent(nil) succeeded; want an error")
	}
	var zero FencedHostAgent
	if got := zero.fencedHome(); got != "" {
		t.Fatalf("zero-value FencedHostAgent.fencedHome() = %q, want \"\" (never panic)", got)
	}
	if _, err := zero.Run(context.Background(), core.StepInput{}, nil); err == nil {
		t.Fatal("zero-value FencedHostAgent.Run succeeded; want an error, never a panic")
	}
}

// TestRun_FencedHostAgentWrongHome_FailsClosedBeforeWorktreeCreation
// proves a FencedHostAgent built for one home, used in a pipeline whose
// Options.Home is a different one, is refused explicitly and early --
// before Run creates any run row or worktree -- rather than silently
// falling back to the unmanaged path in the wrong home.
func TestRun_FencedHostAgentWrongHome_FailsClosedBeforeWorktreeCreation(t *testing.T) {
	pipelineHome := t.TempDir()
	otherHome := t.TempDir()
	blobs, err := blobfs.New(blobfs.WithRoot(otherHome))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = blobs.Close() })
	agent := newSelectedHostAgent(t, otherHome, blobs)
	spy := &worktreeSpy{}
	p := &Pipeline{options: Options{Home: pipelineHome, Worktrees: spy, Agent: agent}}

	result, err := p.Run(context.Background(), LoadResult{Factory: csfs.Factory{Name: "demo", Pipeline: csfs.Pipeline{Stages: []csfs.Stage{{Name: "write", Prompt: "write"}}}}}, "run1", "HEAD")
	if err == nil {
		t.Fatalf("Run with a wrong-home FencedHostAgent succeeded (result = %+v); want a fail-closed error", result)
	}
	if spy.creates != 0 {
		t.Fatalf("Worktrees.Create called %d times; want 0, the mismatch must be refused before any worktree is created", spy.creates)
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

// TestRun_SharesOneDurableGenerationAcrossTwoStageLaunches proves
// Factory #100 Gate 2's "one generation per attempt, never two
// independently minted ones" at the pipeline level: a factory with two
// stages drives Agent.Run (so the engine's prelaunch check) more than
// once per attempt, and both launches must see the identical generation
// that was durably minted before the first one, not two different
// values. It also proves restart reuse: re-deriving the generation for
// the same attempt and home after Run has returned -- standing in for
// a process restart that finds the same attempt again -- returns that
// same value rather than minting a fresh one.
func TestRun_SharesOneDurableGenerationAcrossTwoStageLaunches(t *testing.T) {
	home, _, manager := repoFixture(t)
	agent := &editingAgent{edit: true}
	gh := &recordingGitHub{}
	p := newIntegrationPipeline(t, home, manager, agent, gh)
	load := LoadResult{Factory: csfs.Factory{Name: "demo", Pipeline: csfs.Pipeline{Stages: []csfs.Stage{{Name: "first", Prompt: "one"}, {Name: "second", Prompt: "two"}}}}}
	result, err := p.Run(context.Background(), load, "run1", "HEAD")
	if err != nil || result.Run.State != core.RunSucceeded {
		t.Fatalf("result = %+v, %v", result, err)
	}
	if agent.calls != 2 {
		t.Fatalf("agent calls = %d, want 2 (two launches)", agent.calls)
	}
	attemptID := string(result.Attempt.ID)
	generation, fresh, err := ownership.ReserveGeneration(home, attemptID)
	if err != nil {
		t.Fatal(err)
	}
	if generation == 0 {
		t.Fatal("durable generation is zero after a run with two launches")
	}
	if fresh {
		t.Fatal("re-deriving after Run returned minted a fresh generation instead of reusing the one bound before either launch")
	}
}

// TestRun_FailsClosedWhenGenerationCannotBeDurablyBound proves the
// uncertain-proof path never signals or launches anything: if the
// ownership layer cannot durably bind this attempt's generation (here,
// its own attempts directory cannot be created), the prelaunch check
// fails, DBOS's own Launch never runs, and the agent is never invoked.
func TestRun_FailsClosedWhenGenerationCannotBeDurablyBound(t *testing.T) {
	home, _, manager := repoFixture(t)
	if err := os.WriteFile(filepath.Join(home, ownership.AttemptsSubdir), []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	agent := &editingAgent{edit: true}
	gh := &recordingGitHub{}
	p := newIntegrationPipeline(t, home, manager, agent, gh)
	load := LoadResult{Factory: csfs.Factory{Name: "demo", Pipeline: csfs.Pipeline{Stages: []csfs.Stage{{Name: "one", Prompt: "x"}}}}}
	if _, err := p.Run(context.Background(), load, "run1", "HEAD"); err == nil {
		t.Fatal("want an error when the generation cannot be durably bound")
	}
	if agent.calls != 0 {
		t.Fatalf("agent was launched %d times despite unproven generation binding", agent.calls)
	}
	if len(gh.prs) != 0 {
		t.Fatal("a PR was opened despite the run never having launched")
	}
}

type executorAdapter struct{ core.Executor }

func (a executorAdapter) Run(ctx context.Context, input core.StepInput, _ func(procs.Identity)) (core.StepResult, error) {
	return a.Executor.Run(ctx, input)
}
