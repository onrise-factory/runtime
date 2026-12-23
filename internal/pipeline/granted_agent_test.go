package pipeline

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	blobfs "github.com/onrise-factory/runtime/internal/blob/fs"
	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/csfs"
	"github.com/onrise-factory/runtime/internal/executor/host"
	"github.com/onrise-factory/runtime/internal/ownership"
	"github.com/onrise-factory/runtime/internal/testkit/fakeagent"
)

// buildFakeClaudeLauncher builds the fakeagent binary and a small shell
// wrapper answering --version directly, matching host.go's own
// captureVersion probe convention -- the same fixture
// TestRun_HostExecutesFakeAgent already uses for the unfenced path.
func buildFakeClaudeLauncher(t *testing.T) string {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "fakeagent")
	cmd := exec.Command("go", "build", "-o", binary, "../testkit/fakeagent/cmd/fakeagent") //nolint:gosec // binary is a path in this test's temp directory
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build fakeagent: %v: %s", err, out)
	}
	launcher := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(launcher, []byte(fmt.Sprintf("#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then echo fake-1; exit 0; fi\nexec %q \"$@\"\n", binary)), 0o700); err != nil { //nolint:gosec // this temporary launcher must be executable and contains no credential
		t.Fatal(err)
	}
	return launcher
}

// TestGrantedAgent_RunsThroughPipelineAsTheRealProductionBridge proves
// GrantedAgent -- the production counterpart of the test-only
// executorAdapter -- carries a real managed attempt's two stages through
// a real *host.Executor fenced launch end to end, each stage's own grant
// minted fresh from the identical durable generation
// Pipeline.Run's own prelaunch check already bound.
func TestGrantedAgent_RunsThroughPipelineAsTheRealProductionBridge(t *testing.T) {
	home, bare, manager := repoFixture(t)
	script := filepath.Join(t.TempDir(), "script.json")
	content := `{"steps":[{"kind":"edit","path":"change.txt","content":"changed"},{"kind":"jsonl","line":{"type":"result","subtype":"success","is_error":false,"result":"ok"}}]}`
	if err := os.WriteFile(script, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	launcher := buildFakeClaudeLauncher(t)
	blobs, err := blobfs.New(blobfs.WithRoot(home))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = blobs.Close() })
	hostExec := host.New(blobs, host.WithClaudePath(launcher), host.WithEnv(append(os.Environ(), fakeagent.ScriptEnv+"="+script)), host.WithFencedHome(home))
	agent := &GrantedAgent{Exec: hostExec}
	gh := &recordingGitHub{}
	p := newIntegrationPipeline(t, home, manager, agent, gh)
	load := LoadResult{Factory: csfs.Factory{Name: "demo", Pipeline: csfs.Pipeline{Stages: []csfs.Stage{{Name: "write", Prompt: "write"}}}}}
	result, err := p.Run(context.Background(), load, "run1", "HEAD")
	if err != nil || result.Run.State != core.RunSucceeded || len(gh.prs) != 1 || len(gh.comments) != 1 {
		t.Fatalf("result = %+v, PRs %d, comments %d, err %v", result, len(gh.prs), len(gh.comments), err)
	}
	if gitTest(t, bare, "rev-parse", "refs/heads/onrise/run1") != gitTest(t, filepath.Join(home, "worktrees", "run1"), "rev-parse", "HEAD") {
		t.Fatal("fake agent commit not pushed through the granted bridge")
	}

	// The attempt's own generation was bound exactly once, by Run's
	// prelaunch check, and GrantedAgent's per-step grants never minted a
	// second one.
	attemptID := string(result.Attempt.ID)
	generation, fresh, err := ownership.ReserveGeneration(home, attemptID)
	if err != nil {
		t.Fatal(err)
	}
	if generation == 0 || fresh {
		t.Fatalf("generation = %d fresh = %v, want one durable nonzero value", generation, fresh)
	}
}

// TestGrantedAgent_RefusesToSelfAdmitAnUnboundAttempt proves GrantedAgent
// never mints the durable proof it is supposed to check against: called
// directly for an attempt whose generation was never bound (the
// prelaunch check never ran, or failed), it fails closed instead of
// minting a fresh generation on the spot and granting itself permission.
func TestGrantedAgent_RefusesToSelfAdmitAnUnboundAttempt(t *testing.T) {
	home := t.TempDir()
	blobs, err := blobfs.New(blobfs.WithRoot(home))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = blobs.Close() })
	hostExec := host.New(blobs, host.WithFencedHome(home))
	agent := &GrantedAgent{Exec: hostExec}
	input := core.StepInput{WorkDir: t.TempDir(), RunID: "r", AttemptID: "never-admitted", StepID: "0/run_agent"}
	if _, err := agent.Run(context.Background(), input, nil); err == nil {
		t.Fatal("want an error when no generation was ever durably bound for this attempt")
	}
	if _, _, err := ownership.ReserveGeneration(home, "never-admitted"); err != nil {
		t.Fatal(err)
	}
	// ReserveGeneration above is itself a mint-if-absent call made by the
	// test to inspect state; GrantedAgent's own earlier call must not
	// have been the one that minted it. Re-deriving a second time must
	// report fresh == false either way, which this assertion alone can't
	// distinguish -- the meaningful proof is the error returned above.
}

// TestGrantedAgent_RejectsAnEmptyFencedHome proves GrantedAgent never
// silently treats a misconfigured, empty fenced home as a reason to run
// unfenced: it fails closed before even trying to read any durable
// state.
func TestGrantedAgent_RejectsAnEmptyFencedHome(t *testing.T) {
	home := t.TempDir()
	blobs, err := blobfs.New(blobfs.WithRoot(home))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = blobs.Close() })
	hostExec := host.New(blobs) // no WithFencedHome at all
	agent := &GrantedAgent{Exec: hostExec}
	input := core.StepInput{WorkDir: t.TempDir(), RunID: "r", AttemptID: "a", StepID: "0/run_agent"}
	if _, err := agent.Run(context.Background(), input, nil); !errors.Is(err, host.ErrFencedStartup) {
		t.Fatalf("Run error = %v, want ErrFencedStartup", err)
	}
}
