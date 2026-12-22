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
	"github.com/onrise-factory/runtime/internal/executor/host"
	"github.com/onrise-factory/runtime/internal/ownership"
	"github.com/onrise-factory/runtime/internal/testkit/fakeagent"
)

// TestRun_WithHostAgentBridge_LeavesFencedLaunchEvidence proves
// NewHostAgent correctly bridges an already-selected core.Executor into
// Options.Agent: a Run through it forwards the RunID/StepID/AttemptID
// this package's own compositeExecutor built, unchanged, so a host
// Executor opted into the real fenced launch (host.WithFencedHome) still
// reaches it and leaves durable ownership evidence at the LaunchDir
// derived from those exact IDs. The Executor is constructed directly,
// not through executor.Select: Select's own level-0 default is not yet
// fenced (Factory #100's next atomic activation), so this test exercises
// the bridge and the opt-in option on their own, independent of that
// still-deferred default.
func TestRun_WithHostAgentBridge_LeavesFencedLaunchEvidence(t *testing.T) {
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
	selected := host.New(blobs, host.WithFencedHome(home))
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
