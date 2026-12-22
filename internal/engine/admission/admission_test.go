package admission_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	blobfs "github.com/onrise-factory/runtime/internal/blob/fs"
	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/engine/admission"
	"github.com/onrise-factory/runtime/internal/engine/internal/dispatch"
	"github.com/onrise-factory/runtime/internal/executor/host"
	"github.com/onrise-factory/runtime/internal/ownership"
	"github.com/onrise-factory/runtime/internal/procs"
)

// claudeScriptVersion is reported for --version, before the body's own side effects ever run.
const claudeScriptVersion = "claudescript-test-version"

// claudeScript writes a tiny shell "claude" stand-in for this package.
func claudeScript(t *testing.T, dir, body string) string {
	t.Helper()
	path := filepath.Join(dir, "claude")
	script := "#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then echo " + claudeScriptVersion + "; exit 0; fi\n" + body
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil { //nolint:gosec // test fixture
		t.Fatal(err)
	}
	return path
}

func newBlobStore(t *testing.T) core.BlobStore {
	t.Helper()
	blobs, err := blobfs.New(blobfs.WithRoot(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = blobs.Close() })
	return blobs
}

// A real index-prefixed step ("0/run_agent") matches a kind grant.
func TestManagedDispatchGenerationDelegatesToTheNestedIssuer(t *testing.T) {
	ctx := dispatch.Grant(context.Background(), "attempt-a", "run_agent", 7)
	for _, step := range []string{"run_agent", "0/run_agent"} {
		if gen, ok := admission.ManagedDispatchGeneration(ctx, "attempt-a", step); !ok || gen != 7 {
			t.Fatalf("ManagedDispatchGeneration(%q) = (ok=%v gen=%d), want ok=true gen=7", step, ok, gen)
		}
	}
	if _, ok := admission.ManagedDispatchGeneration(ctx, "attempt-b", "run_agent"); ok {
		t.Fatal("grant for attempt-a accepted for attempt-b")
	}
	if _, ok := admission.ManagedDispatchGeneration(ctx, "attempt-a", "0/other_kind"); ok {
		t.Fatal("grant for run_agent accepted a different step kind despite the index prefix")
	}
	if _, ok := admission.ManagedDispatchGeneration(context.Background(), "attempt-a", "run_agent"); ok {
		t.Fatal("unstamped ctx reported a genuine proof")
	}
}

// A real *host.Executor refuses a plain ctx or a stale grant.
func TestRealHostExecutorRunManagedRequiresAGenuineEngineGrant(t *testing.T) {
	e := host.New(newBlobStore(t), host.WithEnv([]string{"PATH=" + t.TempDir()}), host.WithFencedHome(t.TempDir()))
	input := core.StepInput{WorkDir: t.TempDir(), RunID: "r", AttemptID: "a", StepID: "0/run_agent"}

	if _, err := e.RunManaged(context.Background(), input); !errors.Is(err, host.ErrUnauthorizedLaunch) {
		t.Fatalf("RunManaged on a plain ctx error = %v, want ErrUnauthorizedLaunch", err)
	}
	ctx := dispatch.Grant(context.Background(), "a", "run_agent", 1)
	if _, err := e.RunManaged(ctx, input); !errors.Is(err, host.ErrClaudeNotFound) {
		t.Fatalf("RunManaged with a genuine grant error = %v, want past authorization (ErrClaudeNotFound)", err)
	}
	for _, bad := range []context.Context{
		dispatch.Grant(context.Background(), "other-attempt", "run_agent", 1),
		dispatch.Grant(context.Background(), "a", "other_step", 1),
	} {
		if _, err := e.RunManaged(bad, input); !errors.Is(err, host.ErrUnauthorizedLaunch) {
			t.Fatalf("RunManaged with a mismatched grant error = %v, want ErrUnauthorizedLaunch", err)
		}
	}
}

// A missing attempt or step id fails closed, even past a genuine grant.
func TestRealHostExecutorRunManagedRejectsMissingIdentityEvenWithAGenuineGrant(t *testing.T) {
	for name, input := range map[string]core.StepInput{
		"missing attempt": {RunID: "r", StepID: "0/run_agent"},
		"missing step":    {RunID: "r", AttemptID: "a"},
	} {
		t.Run(name, func(t *testing.T) {
			input.WorkDir = t.TempDir()
			e := host.New(newBlobStore(t), host.WithClaudePath("/nonexistent-claude"), host.WithFencedHome(t.TempDir()))
			ctx := dispatch.Grant(context.Background(), input.AttemptID, input.StepID, 1)
			if _, err := e.RunManaged(ctx, input); !errors.Is(err, host.ErrFencedStartup) {
				t.Fatalf("RunManaged(%s) error = %v, want ErrFencedStartup", name, err)
			}
		})
	}
}

// A symlinked AttemptDir is refused, never followed: no writes outside home.
func TestRealHostExecutorRunManagedRejectsSymlinkedLaunchDirEvenWithAGenuineGrant(t *testing.T) {
	home, outside := t.TempDir(), t.TempDir()
	attemptDir := ownership.AttemptDir(home, "a")
	if err := os.MkdirAll(filepath.Dir(attemptDir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, attemptDir); err != nil {
		t.Fatal(err)
	}
	e := host.New(newBlobStore(t), host.WithClaudePath("/nonexistent-claude"), host.WithFencedHome(home))
	input := core.StepInput{WorkDir: t.TempDir(), RunID: "r", AttemptID: "a", StepID: "0/run_agent"}
	ctx := dispatch.Grant(context.Background(), "a", "run_agent", 1)
	if _, err := e.RunManaged(ctx, input); !errors.Is(err, host.ErrFencedStartup) {
		t.Fatalf("RunManaged error = %v, want ErrFencedStartup", err)
	}
	entries, err := os.ReadDir(outside)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("launch wrote outside home through symlink: %v", entries)
	}
}

// Two real steps under one attempt grant get distinct dirs, one generation.
func TestRealHostExecutorRunManagedDerivesDistinctDirsSharingOneGeneration(t *testing.T) {
	home := t.TempDir()
	claude := claudeScript(t, t.TempDir(), `echo '{"type":"result","is_error":false}'`+"\n")
	e := host.New(newBlobStore(t), host.WithClaudePath(claude), host.WithFencedHome(home))
	generation, err := ownership.BindGeneration(home, "shared-attempt")
	if err != nil {
		t.Fatal(err)
	}
	ctx := dispatch.Grant(context.Background(), "shared-attempt", "run_agent", generation)

	var dirs []string
	for _, step := range []string{"0/run_agent", "1/run_agent"} {
		result, err := e.RunManaged(ctx, core.StepInput{WorkDir: t.TempDir(), RunID: "r", StepID: step, AttemptID: "shared-attempt"})
		if err != nil || result.Status != core.StepSucceeded {
			t.Fatalf("RunManaged(%s): result=%+v err=%v", step, result, err)
		}
		dir, err := ownership.LaunchDir(home, "shared-attempt", step)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(dir); err != nil {
			t.Fatalf("%s left no ownership evidence: %v", step, err)
		}
		dirs = append(dirs, dir)
	}
	if dirs[0] == dirs[1] {
		t.Fatalf("two steps shared one launch directory: %s", dirs[0])
	}
}

// A surviving descendant is confirmed gone by the time RunManaged returns.
func TestRealHostExecutorRunManagedLeaderExitCleansSurvivingDescendant(t *testing.T) {
	home := t.TempDir()
	blobs := newBlobStore(t)
	// Read stdin to EOF before spawning, as the real CLI does.
	const prompt = "after-startup"
	stdinOut := filepath.Join(t.TempDir(), "stdin")
	claude := claudeScript(t, t.TempDir(), fmt.Sprintf("cat > %q\nsleep 30 &\nc=$!\nprintf '{\"type\":\"spawned_detached_child\",\"pid\":%%d}\\n' \"$c\"\n", stdinOut))
	e := host.New(blobs, host.WithClaudePath(claude), host.WithDrainGrace(100*time.Millisecond), host.WithFencedHome(home))
	generation, err := ownership.BindGeneration(home, "leader-exit")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ctx = dispatch.Grant(ctx, "leader-exit", "run_agent", generation)
	input := core.StepInput{WorkDir: t.TempDir(), Prompt: prompt, RunID: "r", StepID: "0/run_agent", AttemptID: "leader-exit"}

	started := time.Now()
	result, err := e.RunManaged(ctx, input)
	if err != nil || result.Status != core.StepFailed || result.CLIVersion != claudeScriptVersion {
		t.Fatalf("direct exit: %+v %v, want CLIVersion %q", result, err, claudeScriptVersion)
	}
	if time.Since(started) > 2*time.Second {
		t.Fatal("output drain exceeded bound")
	}
	got, err := os.ReadFile(stdinOut) //nolint:gosec // test-controlled tempdir path
	if err != nil || string(got) != prompt {
		t.Fatalf("stdin capture = %q, err %v, want %q", got, err, prompt)
	}

	rc, err := blobs.Get(context.Background(), "runs/r/steps/0/run_agent/attempts/leader-exit/transcript.jsonl")
	if err != nil {
		t.Fatalf("missing descendant transcript: %v", err)
	}
	defer func() { _ = rc.Close() }()
	b, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	var childPID int
	for _, line := range strings.Split(string(b), "\n") {
		var event struct {
			Type string `json:"type"`
			PID  int    `json:"pid"`
		}
		if json.Unmarshal([]byte(line), &event) == nil && event.Type == "spawned_detached_child" {
			childPID = event.PID
		}
	}
	if childPID <= 0 || procs.IsAlive(childPID) {
		t.Fatalf("descendant still alive or unreported: %d", childPID)
	}
	dir, err := ownership.LaunchDir(home, "leader-exit", "0/run_agent")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("leader-exit path left no ownership evidence: %v", err)
	}
}
