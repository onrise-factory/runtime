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
			_, err := e.RunManaged(context.Background(), input, 0)
			if !errors.Is(err, host.ErrFencedStartup) {
				t.Fatalf("RunManaged error = %v, want ErrFencedStartup", err)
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
	// RunManaged, the trusted entry point itself, must still fail
	// closed: an empty home is a configuration bug, never something a
	// caller's own authorization can paper over.
	_, err := e.RunManaged(context.Background(), core.StepInput{WorkDir: t.TempDir(), RunID: "r", AttemptID: "a", StepID: "0/run_agent"}, 0)
	if !errors.Is(err, host.ErrFencedStartup) {
		t.Fatalf("RunManaged error = %v, want ErrFencedStartup", err)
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
	// The symlink blocks ownership.BindGeneration too (EnsureDir rejects
	// it before any generation is minted), so the passed-in generation
	// is never checked: deriveFencedLaunch fails first, same as a real
	// caller's -- there is no real value to derive here either.
	_, err := e.RunManaged(context.Background(), core.StepInput{WorkDir: t.TempDir(), RunID: "r", AttemptID: "a", StepID: "0/run_agent"}, 0)
	if !errors.Is(err, host.ErrFencedStartup) {
		t.Fatalf("RunManaged error = %v, want ErrFencedStartup", err)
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
func TestFencedHomeDerivesDistinctDirsSharingOneGeneration(t *testing.T) {
	home := t.TempDir()
	blobs := newFakeBlobStore()
	script := writeScript(t, fakeScript{Lines: []string{`{"type":"result","is_error":false}`}})
	stdinOut := filepath.Join(t.TempDir(), "stdin")
	e := host.New(blobs, host.WithClaudePath(fakeClaudeBin), host.WithEnv(baseEnv("FAKECLAUDE_SCRIPT="+script, "FAKECLAUDE_STDIN_OUT="+stdinOut)), host.WithFencedHome(home))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// BindGeneration is idempotent: calling it here first, before either
	// launch, returns the identical value deriveFencedLaunch will itself
	// re-derive for each step -- the same single durable generation this
	// test exists to prove is shared.
	generation, err := ownership.BindGeneration(home, "shared-attempt")
	if err != nil {
		t.Fatal(err)
	}

	for _, step := range []string{"0/run_agent", "1/run_agent"} {
		// FAKECLAUDE_STDIN_OUT makes fakeclaude block reading stdin until
		// runFenced writes the prompt and closes it, which happens only
		// after this launch's own startup (including the launch parent's
		// process-group verification) has already resolved -- so the
		// fake agent can never race that verification with a fast
		// success exit, the flake a prior run surfaced on a loaded
		// macOS runner. Reading the marker right after each call, before
		// the next call's write overwrites it, also proves each step
		// sent its own prompt rather than one leaking into the other.
		prompt := "prompt-for-" + step
		result, err := e.RunManaged(ctx, core.StepInput{WorkDir: t.TempDir(), Prompt: prompt, RunID: "r", StepID: step, AttemptID: "shared-attempt"}, generation)
		if err != nil || result.Status != core.StepSucceeded {
			t.Fatalf("RunManaged(%s): result=%+v err=%v", step, result, err)
		}
		gotStdin, err := os.ReadFile(stdinOut) //nolint:gosec // test-only: stdinOut is a path this test built itself under t.TempDir()
		if err != nil {
			t.Fatalf("reading stdin-out for %s: %v", step, err)
		}
		if string(gotStdin) != prompt {
			t.Fatalf("stdin for %s = %q, want %q", step, string(gotStdin), prompt)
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
	generation, err := ownership.BindGeneration(home, "leader-exit")
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	result, err := e.RunManaged(ctx, input, generation)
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

// TestFencedHomeOrdinaryRunNeverPerformsTheDynamicFencedLaunch proves
// Factory #100's positive admission boundary: a WithFencedHome
// Executor's own Run -- the one every wrapper, embedding, alias or
// opaque delegate around it ultimately reaches, whatever shape it
// has -- never performs the real dynamic fenced launch itself, for
// any attempt or step, before doing any work for it. Only RunManaged,
// called directly, does.
func TestFencedHomeOrdinaryRunNeverPerformsTheDynamicFencedLaunch(t *testing.T) {
	home := t.TempDir()
	marker := filepath.Join(t.TempDir(), "argv")
	e := host.New(newFakeBlobStore(), host.WithClaudePath(fakeClaudeBin), host.WithEnv(baseEnv("FAKECLAUDE_ARGV_OUT="+marker)), host.WithFencedHome(home))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	for _, input := range []core.StepInput{
		{WorkDir: t.TempDir(), RunID: "r", AttemptID: "a", StepID: "0/run_agent"},
		{WorkDir: t.TempDir(), RunID: "r"},
	} {
		if _, err := e.Run(ctx, input); !errors.Is(err, host.ErrUnauthorizedLaunch) {
			t.Fatalf("Run(%+v) error = %v, want ErrUnauthorizedLaunch", input, err)
		}
	}

	if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("agent ran despite no RunManaged call: %v", statErr)
	}
}

// TestFencedHomeRunManagedAuthorizesIndependentAttemptsOnASharedExecutor
// proves RunManaged's generation argument lives only on its own call,
// never on the Executor: two attempts sharing one Executor each
// succeed on their own terms, with no state for one to overwrite,
// starve, or be satisfied by the other's, and an ordinary (never
// RunManaged) call for a third attempt is still refused.
func TestFencedHomeRunManagedAuthorizesIndependentAttemptsOnASharedExecutor(t *testing.T) {
	home := t.TempDir()
	blobs := newFakeBlobStore()
	script := writeScript(t, fakeScript{Lines: []string{`{"type":"result","is_error":false}`}})
	stdinOut := filepath.Join(t.TempDir(), "stdin")
	e := host.New(blobs, host.WithClaudePath(fakeClaudeBin), host.WithEnv(baseEnv("FAKECLAUDE_SCRIPT="+script, "FAKECLAUDE_STDIN_OUT="+stdinOut)), host.WithFencedHome(home))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	genA, err := ownership.BindGeneration(home, "attempt-a")
	if err != nil {
		t.Fatal(err)
	}
	genB, err := ownership.BindGeneration(home, "attempt-b")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := e.Run(ctx, core.StepInput{WorkDir: t.TempDir(), RunID: "r", AttemptID: "attempt-c", StepID: "0/run_agent"}); !errors.Is(err, host.ErrUnauthorizedLaunch) {
		t.Fatalf("unauthorized attempt-c Run error = %v, want ErrUnauthorizedLaunch", err)
	}

	// FAKECLAUDE_STDIN_OUT makes fakeclaude block reading stdin until
	// runFenced writes the prompt and closes it, which happens only
	// after this launch's own startup (including the launch parent's
	// process-group verification) has already resolved -- so the fake
	// agent can never race that verification with a fast success exit,
	// the flake a prior run surfaced on a loaded macOS runner. Reading
	// the marker right after each call, before the other attempt's call
	// overwrites it, also proves each attempt sent its own prompt on
	// this shared Executor rather than one leaking into the other.
	resultA, err := e.RunManaged(ctx, core.StepInput{WorkDir: t.TempDir(), Prompt: "prompt-for-attempt-a", RunID: "r", AttemptID: "attempt-a", StepID: "0/run_agent"}, genA)
	if err != nil || resultA.Status != core.StepSucceeded {
		t.Fatalf("RunManaged(attempt-a) = %+v, err %v", resultA, err)
	}
	gotA, err := os.ReadFile(stdinOut) //nolint:gosec // test-only: stdinOut is a path this test built itself under t.TempDir()
	if err != nil {
		t.Fatalf("reading stdin-out for attempt-a: %v", err)
	}
	if string(gotA) != "prompt-for-attempt-a" {
		t.Fatalf("stdin for attempt-a = %q, want %q", string(gotA), "prompt-for-attempt-a")
	}

	resultB, err := e.RunManaged(ctx, core.StepInput{WorkDir: t.TempDir(), Prompt: "prompt-for-attempt-b", RunID: "r", AttemptID: "attempt-b", StepID: "0/run_agent"}, genB)
	if err != nil || resultB.Status != core.StepSucceeded {
		t.Fatalf("RunManaged(attempt-b) = %+v, err %v; want attempt-a's call to leave this one unaffected", resultB, err)
	}
	gotB, err := os.ReadFile(stdinOut) //nolint:gosec // test-only: stdinOut is a path this test built itself under t.TempDir()
	if err != nil {
		t.Fatalf("reading stdin-out for attempt-b: %v", err)
	}
	if string(gotB) != "prompt-for-attempt-b" {
		t.Fatalf("stdin for attempt-b = %q, want %q", string(gotB), "prompt-for-attempt-b")
	}
}

// TestFencedHomeRunManagedEarlyErrorLeavesNoStaleAuthorityForLaterCall
// proves an early error inside RunManaged -- before any real launch
// starts -- leaves nothing behind: a later ordinary Run call for the
// identical attempt and step must still be refused, since the earlier
// call's generation argument lived only on its own stack, never on
// the Executor, and so cannot linger to authorize anything else.
func TestFencedHomeRunManagedEarlyErrorLeavesNoStaleAuthorityForLaterCall(t *testing.T) {
	home := t.TempDir()
	marker := filepath.Join(t.TempDir(), "argv")
	// No claude binary reachable on PATH: resolveClaudePath fails
	// before metadata, the command, or the real fenced derivation are
	// ever reached.
	e := host.New(newFakeBlobStore(), host.WithEnv(baseEnv("PATH="+t.TempDir())), host.WithFencedHome(home))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	input := core.StepInput{WorkDir: t.TempDir(), RunID: "r", AttemptID: "a", StepID: "0/run_agent"}

	if _, err := e.RunManaged(ctx, input, 0); !errors.Is(err, host.ErrClaudeNotFound) {
		t.Fatalf("RunManaged early error = %v, want ErrClaudeNotFound", err)
	}

	if _, err := e.Run(ctx, input); !errors.Is(err, host.ErrUnauthorizedLaunch) {
		t.Fatalf("later same-key Run error = %v, want ErrUnauthorizedLaunch", err)
	}
	if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("agent ran despite no trusted authorization: %v", statErr)
	}
}

// TestFencedHomeRunManagedCancellationLeavesNoStaleAuthority proves a
// RunManaged call that never gets to start the real launch, because
// its context was already cancelled, leaves nothing behind either: a
// later ordinary Run call for the identical attempt and step is still
// refused.
func TestFencedHomeRunManagedCancellationLeavesNoStaleAuthority(t *testing.T) {
	home := t.TempDir()
	marker := filepath.Join(t.TempDir(), "argv")
	e := host.New(newFakeBlobStore(), host.WithClaudePath(fakeClaudeBin), host.WithEnv(baseEnv("FAKECLAUDE_ARGV_OUT="+marker)), host.WithFencedHome(home))
	generation, err := ownership.BindGeneration(home, "cancelled-attempt")
	if err != nil {
		t.Fatal(err)
	}
	input := core.StepInput{WorkDir: t.TempDir(), RunID: "r", AttemptID: "cancelled-attempt", StepID: "0/run_agent"}

	cancelledCtx, cancelNow := context.WithCancel(context.Background())
	cancelNow()
	if _, err := e.RunManaged(cancelledCtx, input, generation); err == nil {
		t.Fatal("RunManaged with an already-cancelled context unexpectedly succeeded")
	}

	runCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := e.Run(runCtx, input); !errors.Is(err, host.ErrUnauthorizedLaunch) {
		t.Fatalf("later same-key Run error = %v, want ErrUnauthorizedLaunch", err)
	}
	if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("agent ran despite the authorizing call being cancelled: %v", statErr)
	}
}
