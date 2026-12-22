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
			ctx := ownership.GrantManagedDispatch(context.Background(), input.AttemptID, 1)
			_, err := e.RunManaged(ctx, input)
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
	// genuine dispatch proof can paper over.
	ctx := ownership.GrantManagedDispatch(context.Background(), "a", 1)
	_, err := e.RunManaged(ctx, core.StepInput{WorkDir: t.TempDir(), RunID: "r", AttemptID: "a", StepID: "0/run_agent"})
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
	// it before any generation is minted), so the dispatch proof's own
	// generation is never checked: deriveFencedLaunch fails first, same
	// as a real caller's -- there is no real value to derive here
	// either.
	ctx := ownership.GrantManagedDispatch(context.Background(), "a", 1)
	_, err := e.RunManaged(ctx, core.StepInput{WorkDir: t.TempDir(), RunID: "r", AttemptID: "a", StepID: "0/run_agent"})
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
	e := host.New(blobs, host.WithClaudePath(fakeClaudeBin), host.WithEnv(baseEnv("FAKECLAUDE_SCRIPT="+script)), host.WithFencedHome(home))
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

	managedCtx := ownership.GrantManagedDispatch(ctx, "shared-attempt", generation)
	for _, step := range []string{"0/run_agent", "1/run_agent"} {
		result, err := e.RunManaged(managedCtx, core.StepInput{WorkDir: t.TempDir(), RunID: "r", StepID: step, AttemptID: "shared-attempt"})
		if err != nil || result.Status != core.StepSucceeded {
			t.Fatalf("RunManaged(%s): result=%+v err=%v", step, result, err)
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
	result, err := e.RunManaged(ownership.GrantManagedDispatch(ctx, "leader-exit", generation), input)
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
// proves RunManaged's dispatch proof lives only in each call's own ctx,
// never on the Executor: two attempts sharing one Executor each
// succeed on their own terms, with no state for one to overwrite,
// starve, or be satisfied by the other's, and an ordinary (never
// RunManaged) call for a third attempt is still refused.
func TestFencedHomeRunManagedAuthorizesIndependentAttemptsOnASharedExecutor(t *testing.T) {
	home := t.TempDir()
	blobs := newFakeBlobStore()
	script := writeScript(t, fakeScript{Lines: []string{`{"type":"result","is_error":false}`}})
	e := host.New(blobs, host.WithClaudePath(fakeClaudeBin), host.WithEnv(baseEnv("FAKECLAUDE_SCRIPT="+script)), host.WithFencedHome(home))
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

	resultA, err := e.RunManaged(ownership.GrantManagedDispatch(ctx, "attempt-a", genA), core.StepInput{WorkDir: t.TempDir(), RunID: "r", AttemptID: "attempt-a", StepID: "0/run_agent"})
	if err != nil || resultA.Status != core.StepSucceeded {
		t.Fatalf("RunManaged(attempt-a) = %+v, err %v", resultA, err)
	}
	resultB, err := e.RunManaged(ownership.GrantManagedDispatch(ctx, "attempt-b", genB), core.StepInput{WorkDir: t.TempDir(), RunID: "r", AttemptID: "attempt-b", StepID: "0/run_agent"})
	if err != nil || resultB.Status != core.StepSucceeded {
		t.Fatalf("RunManaged(attempt-b) = %+v, err %v; want attempt-a's call to leave this one unaffected", resultB, err)
	}

	// A call bearing attempt-a's genuine dispatch proof must never
	// authorize a launch for attempt-b: misusing a real proof for
	// another attempt is refused exactly like no proof at all.
	if _, err := e.RunManaged(ownership.GrantManagedDispatch(ctx, "attempt-a", genA), core.StepInput{WorkDir: t.TempDir(), RunID: "r", AttemptID: "attempt-b", StepID: "0/run_agent"}); !errors.Is(err, host.ErrUnauthorizedLaunch) {
		t.Fatalf("attempt-a's proof used for attempt-b error = %v, want ErrUnauthorizedLaunch", err)
	}
}

// TestFencedHomeRunManagedEarlyErrorLeavesNoStaleAuthorityForLaterCall
// proves an early error inside a genuinely admitted RunManaged call --
// before any real launch starts -- leaves nothing behind: a later
// ordinary Run call for the identical attempt and step must still be
// refused, since the earlier call's dispatch proof lived only in its
// own ctx, never on the Executor, and so cannot linger to authorize
// anything else.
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

	if _, err := e.RunManaged(ownership.GrantManagedDispatch(ctx, "a", 1), input); !errors.Is(err, host.ErrClaudeNotFound) {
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
// genuinely admitted RunManaged call that never gets to start the real
// launch, because its context was already cancelled, leaves nothing
// behind either: a later ordinary Run call for the identical attempt
// and step is still refused.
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
	managedCancelledCtx := ownership.GrantManagedDispatch(cancelledCtx, "cancelled-attempt", generation)
	if _, err := e.RunManaged(managedCancelledCtx, input); err == nil {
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

// TestFencedHomeRunManagedRefusesSelfDerivedGenerationWithoutDispatchProof
// proves Factory #100's "resolve at source" fix: a caller that fetches
// the attempt's own correct, durably bound generation itself -- the
// same public ownership.BindGeneration call the real launch path uses
// internally -- and presents it to RunManaged on a plain, unstamped
// ctx still gets no privileged entry, and nothing real-launch-shaped
// happens: generation matching the ownership file is not evidence of
// the engine's own managed admission, and RunManaged accepts no
// generation argument to match it against in the first place.
func TestFencedHomeRunManagedRefusesSelfDerivedGenerationWithoutDispatchProof(t *testing.T) {
	home := t.TempDir()
	marker := filepath.Join(t.TempDir(), "argv")
	e := host.New(newFakeBlobStore(), host.WithClaudePath(fakeClaudeBin), host.WithEnv(baseEnv("FAKECLAUDE_ARGV_OUT="+marker)), host.WithFencedHome(home))
	input := core.StepInput{WorkDir: t.TempDir(), RunID: "r", AttemptID: "unmanaged", StepID: "0/run_agent"}

	// An unmanaged caller can derive the exact same durable generation
	// the real managed path would -- that alone proves nothing about
	// whether this call was ever genuinely admitted.
	if _, err := ownership.BindGeneration(home, "unmanaged"); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := e.RunManaged(ctx, input); !errors.Is(err, host.ErrUnauthorizedLaunch) {
		t.Fatalf("RunManaged on a plain ctx error = %v, want ErrUnauthorizedLaunch", err)
	}
	if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("agent ran despite no genuine dispatch proof: %v", statErr)
	}
}
