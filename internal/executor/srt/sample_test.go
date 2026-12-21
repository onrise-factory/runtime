package srt

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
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

// sampleGitHub is the fake GitHub client TestSampleFactoryClaudeSmoke and
// the offline OpenDraftPR tests below drive. The real pipeline's
// StepEnsureDraftPR step runs once per factory stage (see
// internal/pipeline/executor.go's per-stage stageSteps loop), so a
// two-stage factory calls OpenDraftPR twice by design. The real
// github.Client.OpenDraftPR's documented contract (internal/github/
// pullrequest.go) looks up any existing open PR by owner/repo/head
// first: idempotent for the same identity, but a different head is a
// different PR. OpenDraftPR here mirrors both halves of that: prCalls
// counts every invocation (lifecycle); prsByIdentity keys each PR by
// owner/repo/head so repeats of the same identity return the same PR
// and a different identity never does.
type sampleGitHub struct {
	mu            sync.Mutex
	comments      int
	prCalls       int
	prsByIdentity map[string]*github.PullRequest
}

func prIdentity(owner, repo, head string) string {
	return owner + "/" + repo + "#" + head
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
func (g *sampleGitHub) OpenDraftPR(_ context.Context, owner, repo, head, _, _, _ string) (github.PullRequest, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.prCalls++
	if g.prsByIdentity == nil {
		g.prsByIdentity = map[string]*github.PullRequest{}
	}
	key := prIdentity(owner, repo, head)
	if pr, ok := g.prsByIdentity[key]; ok {
		return *pr, nil
	}
	pr := &github.PullRequest{Number: len(g.prsByIdentity) + 1, Draft: true, State: "open", Head: head}
	g.prsByIdentity[key] = pr
	return *pr, nil
}
func (g *sampleGitHub) PostComment(context.Context, string, string, int, string, string, string, string) (github.Comment, bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.comments++
	return github.Comment{}, true, nil
}

// TestSampleGitHub_OpenDraftPRIsIdempotent is an offline (no Claude, no
// SRT) regression test for the fixture bug this round of factory#99
// found: calling OpenDraftPR twice for the same owner/repo/head, as the
// pipeline's per-stage StepEnsureDraftPR does for a two-stage factory,
// must report the same logical PR identity (Number) both times,
// mirroring the real github.Client.OpenDraftPR's documented idempotent
// contract, while still counting both calls so a caller can assert the
// step actually ran once per stage.
func TestSampleGitHub_OpenDraftPRIsIdempotent(t *testing.T) {
	gh := &sampleGitHub{}
	first, err := gh.OpenDraftPR(context.Background(), "fixture", "sample", "onrise/sample", "main", "sample", "")
	if err != nil {
		t.Fatal(err)
	}
	second, err := gh.OpenDraftPR(context.Background(), "fixture", "sample", "onrise/sample", "main", "sample", "")
	if err != nil {
		t.Fatal(err)
	}
	if gh.prCalls != 2 {
		t.Fatalf("prCalls: got %d, want 2 (one per stage)", gh.prCalls)
	}
	if first.Number != second.Number || first.Number != 1 {
		t.Fatalf("PR identity changed across calls: first=%+v second=%+v", first, second)
	}
}

// TestSampleGitHub_OpenDraftPRRequiresHeadMatch is the negative
// counterpart: two different owner/repo/head identities must never
// collapse into the same PR, and interleaving them must not make a
// repeated identity drift onto the other's PR. Without this, the fake
// could mask a real bug where the pipeline opened a draft PR against
// the wrong branch or repo.
func TestSampleGitHub_OpenDraftPRRequiresHeadMatch(t *testing.T) {
	gh := &sampleGitHub{}
	a1, err := gh.OpenDraftPR(context.Background(), "fixture", "sample", "onrise/run-a", "main", "a", "")
	if err != nil {
		t.Fatal(err)
	}
	b1, err := gh.OpenDraftPR(context.Background(), "fixture", "sample", "onrise/run-b", "main", "b", "")
	if err != nil {
		t.Fatal(err)
	}
	if a1.Number == b1.Number {
		t.Fatalf("distinct heads shared one PR identity: run-a=%+v run-b=%+v", a1, b1)
	}
	a2, err := gh.OpenDraftPR(context.Background(), "fixture", "sample", "onrise/run-a", "main", "a", "")
	if err != nil {
		t.Fatal(err)
	}
	if a2.Number != a1.Number {
		t.Fatalf("run-a identity drifted after an interleaved run-b call: first=%+v second=%+v", a1, a2)
	}
	if gh.prCalls != 3 {
		t.Fatalf("prCalls: got %d, want 3", gh.prCalls)
	}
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

	// factory#99's CLAUDE_CODE_TMPDIR fix now lives in
	// internal/executor/srt/srt.go (claudeCodeTmpdirDefault), applied by
	// Run itself since this call below passes no host.WithEnv of its
	// own. No test-side workaround needed.
	stored := &realBlobs{values: map[string]string{}}
	executor, err := New(stored, home, []string{"api.anthropic.com"}, host.WithClaudePath(claude), host.WithTimeout(5*time.Minute))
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
	wantPRCalls := len(factory.Pipeline.Stages) // StepEnsureDraftPR runs once per stage, by design
	if gh.prCalls != wantPRCalls || len(gh.prsByIdentity) != 1 || gh.comments != 2 {
		t.Fatalf("sample effects: PR calls %d (want %d) distinct PR identities %d comments %d", gh.prCalls, wantPRCalls, len(gh.prsByIdentity), gh.comments)
	}
	work := filepath.Join(home, "worktrees", "sample")
	if _, err := os.Stat(filepath.Join(work, "README.md")); err != nil {
		t.Fatalf("sample output missing: %v", err)
	}
	// Match the actual pipeline contract (internal/pipeline/git.go's
	// commitStage), not a loose substring of the combined log: subject
	// "onrise: <stage.Name>" and an "Onrise-Stage: <index>" trailer in
	// the body, one commit per stage, newest-first in git log order.
	log, err := exec.Command("git", "-C", work, "log", "--format=%s%x01%B%x00", "-2").Output() //nolint:gosec // disposable worktree path
	if err != nil {
		t.Fatal(err)
	}
	records := strings.Split(strings.TrimRight(string(log), "\x00"), "\x00")
	if len(records) != len(factory.Pipeline.Stages) {
		t.Fatalf("stage commit count: got %d want %d: %q", len(records), len(factory.Pipeline.Stages), log)
	}
	stageCommits := make([]int, len(records))
	for i, rec := range records {
		parts := strings.SplitN(rec, "\x01", 2)
		if len(parts) != 2 {
			t.Fatalf("malformed commit record: %q", rec)
		}
		subject, body := parts[0], parts[1]
		stageIdx := -1
		for _, line := range strings.Split(body, "\n") {
			if v, ok := strings.CutPrefix(strings.TrimSpace(line), "Onrise-Stage: "); ok {
				n, err := strconv.Atoi(v)
				if err != nil {
					t.Fatalf("commit %q: bad Onrise-Stage trailer %q: %v", subject, v, err)
				}
				stageIdx = n
			}
		}
		if stageIdx < 0 || stageIdx >= len(factory.Pipeline.Stages) {
			t.Fatalf("commit %q: missing or out-of-range Onrise-Stage trailer (got %d)", subject, stageIdx)
		}
		if want := "onrise: " + factory.Pipeline.Stages[stageIdx].Name; subject != want {
			t.Fatalf("commit for stage %d: subject %q, want %q", stageIdx, subject, want)
		}
		stageCommits[i] = stageIdx
	}
	// git log is newest-first, so the commits must appear in descending
	// stage order: the last stage's commit (review) first, the first
	// stage's commit (draft) last.
	for i, stageIdx := range stageCommits {
		wantStage := len(factory.Pipeline.Stages) - 1 - i
		if stageIdx != wantStage {
			t.Fatalf("stage commit order: position %d has stage %d, want %d: %v", i, stageIdx, wantStage, stageCommits)
		}
	}
	t.Log("sample run: succeeded; distinct, correctly ordered stage commits present")
}
