package engine_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/engine"
	"github.com/onrise-factory/runtime/internal/testkit/fakegithub"
	"github.com/onrise-factory/runtime/spike/harness"
)

// TestShimResume_RecordsBaseCommit_WhenAdapterPersistedIntentButCommitsJSONNever
// is a cross-review regression test (cross-review pass 4): a crash after
// the adapter's own two writes (the Store's attempt intent and this
// package's own attemptRow) land, but before the intent-recorded hook
// ever runs, leaves no commits.json at all. Resume used to decide
// whether there was anything to resume from commits.json's own
// existence, so it returned early without ever opening the engine or
// calling Recover -- stranding the attempt. It must decide from adapter
// state instead. This test simulates that exact crash window by making
// the hook fail right after both adapter writes commit (never reaching
// the harness.RecordCommits/Announce(K1) calls that would ordinarily
// follow), then calls the real Resume and asserts the attempt is still
// recovered, reaching RunWaitingApproval exactly once, with the
// base-commit record written from what the adapter actually persisted.
func TestShimResume_RecordsBaseCommit_WhenAdapterPersistedIntentButCommitsJSONNever(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	worktreeDir := filepath.Join(home, "worktree")
	if err := os.Mkdir(worktreeDir, 0o750); err != nil {
		t.Fatalf("mkdir worktree: %v", err)
	}

	self, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	agentBin, err := copyHarnessBinary(self, filepath.Join(t.TempDir(), "fakeagent"))
	if err != nil {
		t.Fatalf("copyHarnessBinary: %v", err)
	}
	gh, err := fakegithub.Listen("127.0.0.1:0", filepath.Join(t.TempDir(), "github.jsonl"))
	if err != nil {
		t.Fatalf("fakegithub.Listen: %v", err)
	}
	defer func() { _ = gh.Close() }()

	env := &harness.Env{
		Home:        home,
		WorktreeDir: worktreeDir,
		GitHubAddr:  gh.URL,
		AgentBinary: agentBin,
		Announce:    func(harness.KillPoint) error { return nil },
		Status:      func(string) error { return nil },
	}
	run := harness.RunSpec{RunID: "run-pass4", AttemptID: "attempt-pass4"}

	baseCommit, err := shimInitWorktreeRepo(env.WorktreeDir)
	if err != nil {
		t.Fatalf("shimInitWorktreeRepo: %v", err)
	}

	eng, store, err := openShim(ctx, env, run)
	if err != nil {
		t.Fatalf("openShim: %v", err)
	}
	if err := shimCreateRun(ctx, store, run.RunID); err != nil {
		t.Fatalf("shimCreateRun: %v", err)
	}
	simulatedCrash := errors.New("simulated crash: killed after both adapter writes, before commits.json")
	engine.SetIntentRecordedHookForTest(eng, func(string, string) error {
		return simulatedCrash
	})
	attempt := core.Attempt{ID: core.AttemptID(run.AttemptID), BaseCommit: baseCommit, StartedAt: time.Now().UTC()}
	if err := eng.Start(ctx, run.RunID, attempt, harnessGate); !errors.Is(err, simulatedCrash) {
		t.Fatalf("Start: want the simulated crash error, got %v", err)
	}
	if err := eng.Close(); err != nil {
		t.Fatalf("eng.Close: %v", err)
	}

	if _, _, err := harness.LoadCommits(env.Home); err == nil {
		t.Fatal("LoadCommits before Resume: want an error (no file yet), got nil")
	}

	s := &shimEngine{}
	if err := s.Resume(ctx, env, run); err != nil {
		t.Fatalf("Resume: %v", err)
	}

	gotBase, gotResult, err := harness.LoadCommits(env.Home)
	if err != nil {
		t.Fatalf("LoadCommits after Resume: %v", err)
	}
	if gotBase != baseCommit {
		t.Fatalf("LoadCommits after Resume: base = %q, want the adapter's own %q", gotBase, baseCommit)
	}
	if gotResult == "" {
		t.Fatal("LoadCommits after Resume: result = \"\", want the recovered attempt's own result commit")
	}

	got, err := shimGetRun(ctx, store, run.RunID)
	if err != nil {
		t.Fatalf("shimGetRun after Resume: %v", err)
	}
	if got.State != core.RunWaitingApproval {
		t.Fatalf("run state after Resume: %q, want %q", got.State, core.RunWaitingApproval)
	}
}
