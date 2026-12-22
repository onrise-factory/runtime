package pipeline

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	blobfs "github.com/onrise-factory/runtime/internal/blob/fs"
	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/csfs"
	"github.com/onrise-factory/runtime/internal/executor"
	"github.com/onrise-factory/runtime/internal/ownership"
	"github.com/onrise-factory/runtime/internal/testkit/fakeagent"
)

// TestRun_WithProductionHostAgentBridge_ActivatesRealFencedLaunch proves
// the missing production wiring blocker #2 names: executor.Select,
// before this, was only ever called from test code. Here it selects the
// real level-0 host executor, and NewHostAgent (non-test code) bridges it
// into Options.Agent, so a Run through it reaches the real fenced launch
// path -- durable ownership evidence appears at the LaunchDir derived
// from the correct RunID/StepID/AttemptID this package's own
// compositeExecutor built -- while still succeeding end-to-end, matching
// Options.Agent's existing contract for every other, hand-written Agent
// this package already accepts.
func TestRun_WithProductionHostAgentBridge_ActivatesRealFencedLaunch(t *testing.T) {
	home, _, manager := repoFixture(t)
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
	binDir := filepath.Dir(launcher)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv(fakeagent.ScriptEnv, script)

	blobs, err := blobfs.New(blobfs.WithRoot(home))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = blobs.Close() })
	selected, err := executor.Select(0, blobs, home)
	if err != nil {
		t.Fatalf("executor.Select: %v", err)
	}
	agent := NewHostAgent(selected)
	gh := &recordingGitHub{}
	p := newIntegrationPipeline(t, home, manager, agent, gh)
	result, err := p.Run(context.Background(), LoadResult{Factory: csfs.Factory{Name: "demo", Pipeline: csfs.Pipeline{Stages: []csfs.Stage{{Name: "write", Prompt: "write"}}}}}, "run1", "HEAD")
	if err != nil || result.Run.State != core.RunSucceeded {
		t.Fatalf("result = %+v, err %v", result, err)
	}

	launchDir, err := ownership.LaunchDir(home, string(result.Attempt.ID), "0/"+string(core.StepRunAgent))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(launchDir); err != nil {
		t.Fatalf("production bridge left no ownership evidence at %s: %v", launchDir, err)
	}
}
