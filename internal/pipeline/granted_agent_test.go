package pipeline

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"

	blobfs "github.com/onrise-factory/runtime/internal/blob/fs"
	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/csfs"
	"github.com/onrise-factory/runtime/internal/executor/host"
	"github.com/onrise-factory/runtime/internal/ownership"
	"github.com/onrise-factory/runtime/internal/pipeline/internal/mint"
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
// GrantedAgent carries a real managed attempt through a real
// *host.Executor fenced launch end to end, each stage's own grant
// minted from the one generation Pipeline.Run's prelaunch check bound.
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

	// The generation was bound exactly once; per-step grants minted none.
	attemptID := string(result.Attempt.ID)
	generation, fresh, err := ownership.ReserveGeneration(home, attemptID)
	if err != nil {
		t.Fatal(err)
	}
	if generation == 0 || fresh {
		t.Fatalf("generation = %d fresh = %v, want one durable nonzero value", generation, fresh)
	}
}

// TestGrantedAgent_RunRefusesToSelfAdmit proves Run -- the plain,
// grant-less Agent entry point -- is always refused, even when a
// generation is bound: the only legitimate entry is RunStep.
func TestGrantedAgent_RunRefusesToSelfAdmit(t *testing.T) {
	home := t.TempDir()
	blobs, err := blobfs.New(blobfs.WithRoot(home))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = blobs.Close() })
	if _, err := ownership.BindGeneration(home, "attempt1"); err != nil {
		t.Fatal(err)
	}
	hostExec := host.New(blobs, host.WithFencedHome(home))
	agent := &GrantedAgent{Exec: hostExec}
	input := core.StepInput{WorkDir: t.TempDir(), RunID: "r", AttemptID: "attempt1", StepID: "0/run_agent"}
	if _, err := agent.Run(context.Background(), input, nil); !errors.Is(err, errGrantedAgentRequiresGrant) {
		t.Fatalf("Run error = %v, want errGrantedAgentRequiresGrant", err)
	}
}

// TestRunGranted_RejectsAnUnboundAttemptWithoutMintingAGeneration proves
// RunGranted's own check is strictly read-only: for an attempt whose
// generation was never bound, it fails closed without ever creating the
// generation file as a side effect of checking.
func TestRunGranted_RejectsAnUnboundAttemptWithoutMintingAGeneration(t *testing.T) {
	home := t.TempDir()
	blobs, err := blobfs.New(blobfs.WithRoot(home))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = blobs.Close() })
	hostExec := host.New(blobs, host.WithFencedHome(home))
	input := core.StepInput{WorkDir: t.TempDir(), RunID: "r", AttemptID: "never-admitted", StepID: "0/run_agent"}
	g, err := mint.Mint("r", "never-admitted", "0/run_agent", 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hostExec.RunGranted(context.Background(), input, g); err == nil {
		t.Fatal("want an error when no generation was ever durably bound for this attempt")
	}
	if _, statErr := os.Stat(ownership.GenerationFile(home, "never-admitted")); !os.IsNotExist(statErr) {
		t.Fatalf("RunGranted minted a generation as a side effect of checking: stat err = %v", statErr)
	}
}

// TestRunGranted_RejectsAGrantForADifferentStepOrAttemptOrRun proves a
// grant minted for one exact invocation never authorizes a different
// run, attempt or stage, even when the generation legitimately matches.
func TestRunGranted_RejectsAGrantForADifferentStepOrAttemptOrRun(t *testing.T) {
	home := t.TempDir()
	blobs, err := blobfs.New(blobfs.WithRoot(home))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = blobs.Close() })
	hostExec := host.New(blobs, host.WithFencedHome(home))
	generation, err := ownership.BindGeneration(home, "attempt1")
	if err != nil {
		t.Fatal(err)
	}
	input := core.StepInput{WorkDir: t.TempDir(), RunID: "run1", AttemptID: "attempt1", StepID: "0/run_agent"}

	cases := map[string]struct{ run, attempt, step string }{
		"different step":    {"run1", "attempt1", "1/run_agent"},
		"different attempt": {"run1", "attempt2", "0/run_agent"},
		"different run":     {"run2", "attempt1", "0/run_agent"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			g, err := mint.Mint(c.run, c.attempt, c.step, generation)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := hostExec.RunGranted(context.Background(), input, g); !errors.Is(err, host.ErrFencedStartup) {
				t.Fatalf("RunGranted wrongly accepted a grant naming run=%s attempt=%s step=%s: err=%v", c.run, c.attempt, c.step, err)
			}
		})
	}
}

// TestRunGranted_RejectsAStaleGrantAfterTheAttemptWasRebound proves
// RunGranted never trusts grant.Generation alone: a stale grant naming
// a generation that no longer matches the durable one is refused.
func TestRunGranted_RejectsAStaleGrantAfterTheAttemptWasRebound(t *testing.T) {
	home := t.TempDir()
	blobs, err := blobfs.New(blobfs.WithRoot(home))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = blobs.Close() })
	hostExec := host.New(blobs, host.WithFencedHome(home))
	input := core.StepInput{WorkDir: t.TempDir(), RunID: "run1", AttemptID: "attempt1", StepID: "0/run_agent"}

	staleGrant, err := mint.Mint("run1", "attempt1", "0/run_agent", 999)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ownership.BindGeneration(home, "attempt1"); err != nil {
		t.Fatal(err)
	}
	if _, err := hostExec.RunGranted(context.Background(), input, staleGrant); !errors.Is(err, host.ErrFencedStartup) {
		t.Fatalf("RunGranted accepted a stale generation: err=%v", err)
	}
}

// newSucceedingGrantedFixture builds a *host.Executor whose fake agent
// always succeeds, plus the matching input and an already-minted grant
// for it, shared by the duplicate and concurrent-duplicate tests below.
func newSucceedingGrantedFixture(t *testing.T) (*host.Executor, core.StepInput, mint.Grant, *blobfs.Store) {
	t.Helper()
	home := t.TempDir()
	launcher := buildFakeClaudeLauncher(t)
	blobs, err := blobfs.New(blobfs.WithRoot(home))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = blobs.Close() })
	script := filepath.Join(t.TempDir(), "script.json")
	if err := os.WriteFile(script, []byte(`{"steps":[{"kind":"jsonl","line":{"type":"result","subtype":"success","is_error":false,"result":"ok"}}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	hostExec := host.New(blobs, host.WithClaudePath(launcher), host.WithEnv(append(os.Environ(), fakeagent.ScriptEnv+"="+script)), host.WithFencedHome(home))
	generation, err := ownership.BindGeneration(home, "attempt1")
	if err != nil {
		t.Fatal(err)
	}
	input := core.StepInput{WorkDir: t.TempDir(), RunID: "run1", AttemptID: "attempt1", StepID: "0/run_agent"}
	g, err := mint.Mint("run1", "attempt1", "0/run_agent", generation)
	if err != nil {
		t.Fatal(err)
	}
	return hostExec, input, g, blobs
}

// readBlobForTest reads key's full contents, failing on any error.
func readBlobForTest(t *testing.T, blobs *blobfs.Store, key string) []byte {
	t.Helper()
	rc, err := blobs.Get(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rc.Close() }()
	data, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// TestRunGranted_RejectsADuplicateCallBeforeAnyMetadataOrExecution
// proves a repeat RunGranted call is rejected, and that it never
// changes the metadata the first call already wrote.
func TestRunGranted_RejectsADuplicateCallBeforeAnyMetadataOrExecution(t *testing.T) {
	hostExec, input, g, blobs := newSucceedingGrantedFixture(t)

	if result, err := hostExec.RunGranted(context.Background(), input, g); err != nil || result.Status != core.StepSucceeded {
		t.Fatalf("first call: result=%+v err=%v", result, err)
	}
	metaKey := fmt.Sprintf("runs/%s/steps/%s/attempts/%s/metadata.json", input.RunID, input.StepID, input.AttemptID)
	metaBefore := readBlobForTest(t, blobs, metaKey)

	if _, err := hostExec.RunGranted(context.Background(), input, g); err == nil {
		t.Fatal("want the duplicate call to be rejected")
	}
	metaAfter := readBlobForTest(t, blobs, metaKey)
	if string(metaBefore) != string(metaAfter) {
		t.Fatal("duplicate call changed the metadata blob the first call already wrote")
	}
}

// TestRunGranted_ConcurrentDuplicateCallsNeverBothWriteMetadata proves
// under a genuine race between two concurrent identical calls, exactly
// one succeeds; the loser never reaches its own metadata write.
func TestRunGranted_ConcurrentDuplicateCallsNeverBothWriteMetadata(t *testing.T) {
	hostExec, input, g, _ := newSucceedingGrantedFixture(t)

	var wg sync.WaitGroup
	results := make([]error, 2)
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, results[i] = hostExec.RunGranted(context.Background(), input, g)
		}(i)
	}
	wg.Wait()

	successes := 0
	for _, err := range results {
		if err == nil {
			successes++
		}
	}
	if successes != 1 {
		t.Fatalf("want exactly one of two concurrent duplicate calls to succeed, got %d (errors: %v)", successes, results)
	}
}

// TestRunGranted_CancellationFailsSafelyBeforeAnyMetadata proves an
// already-cancelled context fails closed before creating the launch
// directory.
func TestRunGranted_CancellationFailsSafelyBeforeAnyMetadata(t *testing.T) {
	home := t.TempDir()
	blobs, err := blobfs.New(blobfs.WithRoot(home))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = blobs.Close() })
	hostExec := host.New(blobs, host.WithFencedHome(home))
	generation, err := ownership.BindGeneration(home, "attempt1")
	if err != nil {
		t.Fatal(err)
	}
	input := core.StepInput{WorkDir: t.TempDir(), RunID: "run1", AttemptID: "attempt1", StepID: "0/run_agent"}
	g, err := mint.Mint("run1", "attempt1", "0/run_agent", generation)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := hostExec.RunGranted(ctx, input, g); err == nil {
		t.Fatal("want an error for an already-cancelled context")
	}
	launchDir, err := ownership.LaunchDir(home, "attempt1", "0/run_agent")
	if err != nil {
		t.Fatal(err)
	}
	if _, statErr := os.Stat(launchDir); !os.IsNotExist(statErr) {
		t.Fatalf("cancelled call still created the launch directory: stat err = %v", statErr)
	}
}

// TestGrantedAgent_RejectsAnEmptyFencedHome proves RunStep fails closed
// for a misconfigured, empty fenced host.Executor.
func TestGrantedAgent_RejectsAnEmptyFencedHome(t *testing.T) {
	home := t.TempDir()
	blobs, err := blobfs.New(blobfs.WithRoot(home))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = blobs.Close() })
	hostExec := host.New(blobs) // no WithFencedHome at all
	agent := &GrantedAgent{Exec: hostExec}
	g, err := mint.Mint("r", "a", "0/run_agent", 1)
	if err != nil {
		t.Fatal(err)
	}
	input := core.StepInput{WorkDir: t.TempDir(), RunID: "r", AttemptID: "a", StepID: "0/run_agent"}
	if _, err := agent.RunStep(context.Background(), input, g); !errors.Is(err, host.ErrFencedStartup) {
		t.Fatalf("RunStep error = %v, want ErrFencedStartup", err)
	}
}
