package host_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/executor/host"
	"github.com/onrise-factory/runtime/internal/ownership"
	"github.com/onrise-factory/runtime/internal/procs"
)

// TestFencedHomeRejectsMissingAttemptOrStepID proves WithFencedHome fails
// closed, before ever starting the agent, when a caller's StepInput is
// missing the attempt or step id a real fenced launch's own ownership
// directory must be derived from -- an unproven launch must never run.
func TestFencedHomeRejectsMissingAttemptOrStepID(t *testing.T) {
	for name, input := range map[string]core.StepInput{
		"missing both":    {WorkDir: "w", RunID: "r"},
		"missing attempt": {WorkDir: "w", RunID: "r", StepID: "0/run_agent"},
		"missing step":    {WorkDir: "w", RunID: "r", AttemptID: "a"},
	} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			marker := filepath.Join(t.TempDir(), "argv")
			e := host.New(newFakeBlobStore(), host.WithClaudePath(fakeClaudeBin), host.WithEnv(baseEnv("FAKECLAUDE_ARGV_OUT="+marker)), host.WithFencedHome(home))
			input.WorkDir = t.TempDir()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, err := e.Run(ctx, input)
			if !errors.Is(err, host.ErrFencedStartup) {
				t.Fatalf("Run error = %v, want ErrFencedStartup", err)
			}
			if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("agent ran despite missing attempt/step id: %v", statErr)
			}
		})
	}
}

// TestFencedHomeEmptyNeverDowngradesToUnfenced proves WithFencedHome("")
// fails closed instead of silently running the agent unfenced: a caller
// that opted into fencing but passed no home has a configuration bug,
// and launching anyway would be exactly the downgrade this guards.
func TestFencedHomeEmptyNeverDowngradesToUnfenced(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "argv")
	e := host.New(newFakeBlobStore(), host.WithClaudePath(fakeClaudeBin), host.WithEnv(baseEnv("FAKECLAUDE_ARGV_OUT="+marker)), host.WithFencedHome(""))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := e.Run(ctx, core.StepInput{WorkDir: t.TempDir(), RunID: "r", AttemptID: "a", StepID: "0/run_agent"})
	if !errors.Is(err, host.ErrFencedStartup) {
		t.Fatalf("Run error = %v, want ErrFencedStartup", err)
	}
	if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("agent ran unfenced despite empty fenced home: %v", statErr)
	}
}

// TestFencedHomeRejectsSymlinkedLaunchDir proves a symlink planted at the
// launch directory's own parent -- the attempt's AttemptDir, which a
// prior attempt under a reused or attacker-influenced home could leave
// behind -- is refused rather than followed: Reserve must never be
// authorized to write through it into an arbitrary outside location.
func TestFencedHomeRejectsSymlinkedLaunchDir(t *testing.T) {
	home := t.TempDir()
	outside := t.TempDir()
	attemptDir := ownership.AttemptDir(home, "a")
	if err := os.MkdirAll(filepath.Dir(attemptDir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, attemptDir); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "argv")
	e := host.New(newFakeBlobStore(), host.WithClaudePath(fakeClaudeBin), host.WithEnv(baseEnv("FAKECLAUDE_ARGV_OUT="+marker)), host.WithFencedHome(home))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := e.Run(ctx, core.StepInput{WorkDir: t.TempDir(), RunID: "r", AttemptID: "a", StepID: "0/run_agent"})
	if !errors.Is(err, host.ErrFencedStartup) {
		t.Fatalf("Run error = %v, want ErrFencedStartup", err)
	}
	entries, err := os.ReadDir(outside)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("launch wrote outside home through symlink: %v", entries)
	}
	if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("agent ran despite symlinked launch directory: %v", statErr)
	}
}

// TestFencedHomeDerivesDistinctDirsSharingOneGeneration proves two steps
// of the same attempt each get their own ownership launch directory
// (never reused across steps -- Reserve refuses a second launch in one
// directory) while sharing the identical durable generation
// ownership.BindGeneration mints once per attempt, matching what the
// engine's own managed-attempt admission later re-derives and compares.
//
// The fixture must not let the fast-success fake agent race the host's
// own startup verification: without a stdin handshake, fakeclaude emits
// its single result line and exits as soon as it is exec'd, so a step's
// identity/group verification can still be settling when the agent is
// already gone. FAKECLAUDE_STDIN_OUT makes it block on reading stdin
// first, and runFenced writes and closes stdin only once that
// verification has resolved -- the same handshake
// TestFencedRunDirectExitCleansSurvivingDescendant relies on -- so a
// step's recorded success here can never be ahead of it. Each step gets
// its own distinct prompt, checked and cleared immediately after that
// step's Run call, so a stale leftover from the other step's handshake
// can never be mistaken for this step's own.
func TestFencedHomeDerivesDistinctDirsSharingOneGeneration(t *testing.T) {
	home := t.TempDir()
	blobs := newFakeBlobStore()
	script := writeScript(t, fakeScript{Lines: []string{`{"type":"result","is_error":false}`}})
	stdin := filepath.Join(t.TempDir(), "stdin")
	e := host.New(blobs, host.WithClaudePath(fakeClaudeBin), host.WithEnv(baseEnv("FAKECLAUDE_SCRIPT="+script, "FAKECLAUDE_STDIN_OUT="+stdin)), host.WithFencedHome(home))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	for _, step := range []string{"0/run_agent", "1/run_agent"} {
		prompt := "prompt-" + step
		result, err := e.Run(ctx, core.StepInput{WorkDir: t.TempDir(), RunID: "r", StepID: step, AttemptID: "shared-attempt", Prompt: prompt})
		if err != nil || result.Status != core.StepSucceeded {
			t.Fatalf("Run(%s): result=%+v err=%v", step, result, err)
		}
		got, err := os.ReadFile(stdin) //nolint:gosec // test-owned path under t.TempDir
		if err != nil || string(got) != prompt {
			t.Fatalf("Run(%s): stdin handshake = %q, %v, want %q (no stale pass from the other step)", step, got, err, prompt)
		}
		if err := os.Remove(stdin); err != nil {
			t.Fatalf("Run(%s): clearing stdin capture before the next step: %v", step, err)
		}
	}

	dir0, err := ownership.LaunchDir(home, "shared-attempt", "0/run_agent")
	if err != nil {
		t.Fatal(err)
	}
	dir1, err := ownership.LaunchDir(home, "shared-attempt", "1/run_agent")
	if err != nil {
		t.Fatal(err)
	}
	if dir0 == dir1 {
		t.Fatalf("two steps shared one launch directory: %s", dir0)
	}
	if _, err := os.Stat(dir0); err != nil {
		t.Fatalf("stage 0 left no ownership evidence: %v", err)
	}
	if _, err := os.Stat(dir1); err != nil {
		t.Fatalf("stage 1 left no ownership evidence: %v", err)
	}
	generation, fresh, err := ownership.ReserveGeneration(home, "shared-attempt")
	if err != nil {
		t.Fatal(err)
	}
	if generation == 0 || fresh {
		t.Fatalf("generation = %d fresh = %v, want one durable nonzero value shared by both launches", generation, fresh)
	}
}

// TestFencedHomeLeaderExitCleansSurvivingDescendant is Factory #100's
// leader-exit proof at the real host-launch layer: WithFencedHome's own
// derived dir/permit drives the exact same procs.LaunchFenced path
// WithFencedLaunch's own fenced_test.go coverage already proves cleans a
// surviving descendant after a direct leader exit (TestFencedRun
// DirectExitCleansSurvivingDescendant) -- this proves that guarantee
// still holds when the dir/permit come from the real, per-attempt
// activation path instead of a fixed test value, and that the real
// ownership record left behind names this launch's own attempt/step.
func TestFencedHomeLeaderExitCleansSurvivingDescendant(t *testing.T) {
	home := t.TempDir()
	blobs := newFakeBlobStore()
	stdin := filepath.Join(t.TempDir(), "stdin")
	e := host.New(blobs, host.WithClaudePath(fakeClaudeBin), host.WithEnv(baseEnv("FAKECLAUDE_SPAWN_DETACHED_CHILD=1", "FAKECLAUDE_STDIN_OUT="+stdin)), host.WithDrainGrace(100*time.Millisecond), host.WithFencedHome(home))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	input := core.StepInput{WorkDir: t.TempDir(), Prompt: "after-startup", RunID: "r", StepID: "0/run_agent", AttemptID: "leader-exit"}
	started := time.Now()
	result, err := e.Run(ctx, input)
	if err != nil || result.Status != core.StepFailed {
		t.Fatalf("direct exit: %+v %v", result, err)
	}
	if time.Since(started) > 2*time.Second {
		t.Fatal("output drain exceeded bound")
	}

	b, ok := blobs.get("runs/r/steps/0/run_agent/attempts/leader-exit/transcript.jsonl")
	if !ok {
		t.Fatal("missing descendant transcript")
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
