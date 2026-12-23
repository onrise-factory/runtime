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
	"github.com/onrise-factory/runtime/internal/engine"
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

// TestRun_ManagedHostAgentAdmitsAndCompletesSuccessiveStages proves
// Factory #100's activation end to end through the real, blessed
// production path: pipeline.NewManagedHostAgent, wired as a Pipeline's
// own Agent, drives a real two-stage factory entirely through
// Engine.AdmitStepLaunch and host.Executor.RunAdmitted -- no fake
// admission, no fake engine, and the managed host's own unadmitted
// Run never reached at all (it would refuse with host.ErrManagedHost
// if it ever were). Both stages' own launch directories end up with a
// genuine ownership.Complete record under the one durable generation
// Pipeline.Run bound before either launched.
func TestRun_ManagedHostAgentAdmitsAndCompletesSuccessiveStages(t *testing.T) {
	home, bare, manager := repoFixture(t)
	counter := filepath.Join(t.TempDir(), "counter")
	launcher := filepath.Join(t.TempDir(), "claude")
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = \"--version\" ]; then echo fake-1; exit 0; fi\n" +
		"n=$(cat \"$COUNTER_FILE\" 2>/dev/null || echo 0)\n" +
		"n=$((n+1))\n" +
		"echo \"$n\" > \"$COUNTER_FILE\"\n" +
		"echo \"stage-$n\" > \"change-$n.txt\"\n" +
		"echo '{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":false,\"result\":\"ok\"}'\n"
	if err := os.WriteFile(launcher, []byte(script), 0o700); err != nil { //nolint:gosec // this temporary launcher must be executable and contains no credential
		t.Fatal(err)
	}
	blobs, err := blobfs.New(blobfs.WithRoot(home))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = blobs.Close() })
	agent := NewManagedHostAgent(blobs, home, host.WithClaudePath(launcher), host.WithEnv(append(os.Environ(), "COUNTER_FILE="+counter)))
	gh := &recordingGitHub{}
	p := newIntegrationPipeline(t, home, manager, agent, gh)
	load := LoadResult{Factory: csfs.Factory{Name: "demo", Pipeline: csfs.Pipeline{Stages: []csfs.Stage{{Name: "first", Prompt: "one"}, {Name: "second", Prompt: "two"}}}}}
	result, err := p.Run(context.Background(), load, "run1", "HEAD")
	if err != nil || result.Run.State != core.RunSucceeded || len(gh.prs) != 1 || len(gh.comments) != 2 {
		t.Fatalf("result = %+v, PRs %d, comments %d, err %v", result, len(gh.prs), len(gh.comments), err)
	}
	if gitTest(t, bare, "rev-parse", "refs/heads/onrise/run1") != gitTest(t, filepath.Join(home, "worktrees", "run1"), "rev-parse", "HEAD") {
		t.Fatal("managed host agent's commits not pushed")
	}
	attemptID := string(result.Attempt.ID)
	generation, fresh, err := ownership.ReserveGeneration(home, attemptID)
	if err != nil {
		t.Fatal(err)
	}
	if fresh {
		t.Fatal("generation was not durably bound before either launch")
	}
	for _, step := range []string{"0/run_agent", "1/run_agent"} {
		dir, err := ownership.LaunchDir(home, attemptID, step)
		if err != nil {
			t.Fatal(err)
		}
		lock, err := ownership.AcquireReadOnly(context.Background(), dir)
		if err != nil {
			t.Fatalf("step %s: AcquireReadOnly: %v", step, err)
		}
		record, err := lock.Read()
		_ = lock.Close()
		if err != nil {
			t.Fatalf("step %s: Read: %v", step, err)
		}
		if record.Phase != ownership.Complete || record.Generation != generation {
			t.Fatalf("step %s record = %+v, want phase=complete generation=%d", step, record, generation)
		}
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

// admitCall is one recorded (*fakeAdmitter).AdmitStepLaunch invocation.
type admitCall struct{ runID, attemptID, baseCommit, step string }

// fakeAdmitter is an engine.StepAdmitter standing in for a real
// *engine.Engine: these tests exercise compositeExecutor's own
// routing decision -- does it hand RunAdmitted this exact admitter
// and baseCommit, for this exact step -- never AdmitStepLaunch's own
// logic, which internal/engine already covers. Its AdmitStepLaunch is
// called by admittedAgent.RunAdmitted below, standing in for what
// host.Executor.RunAdmitted does for real: ask admitter itself, at
// the moment of use.
type fakeAdmitter struct {
	calls  []admitCall
	errFor map[string]error
}

func (f *fakeAdmitter) Home() string { return "fake-home" }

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

func (a *admittedAgent) RunAdmitted(ctx context.Context, input core.StepInput, admitter engine.StepAdmitter, baseCommit string) (core.StepResult, error) {
	a.admittedCalls = append(a.admittedCalls, input)
	if _, err := admitter.AdmitStepLaunch(ctx, input.RunID, input.AttemptID, baseCommit, input.StepID); err != nil {
		return core.StepResult{}, err
	}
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
