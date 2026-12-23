package host_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/executor/host"
	"github.com/onrise-factory/runtime/internal/ownership"
)

// grantFor mints a grant naming exactly input's own run/attempt/step,
// against whatever generation is already durably bound for home/attempt
// (minting it fresh if this is the first call for that attempt, matching
// what pipeline's own prelaunch check does before any real launch).
func grantFor(t *testing.T, home string, input core.StepInput) ownership.StepGrant {
	t.Helper()
	generation, err := ownership.BindGeneration(home, input.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	grant, err := ownership.MintStepGrant(input.RunID, input.AttemptID, input.StepID, generation)
	if err != nil {
		t.Fatal(err)
	}
	return grant
}

// TestRunGrantedRejectsGrantForADifferentStep proves a grant minted for
// one exact step of an attempt never authorizes a launch of another step
// of that same attempt, even though every other field (run, attempt,
// generation) is genuinely valid and the generation is the one truly
// bound for this attempt.
func TestRunGrantedRejectsGrantForADifferentStep(t *testing.T) {
	home := t.TempDir()
	marker := filepath.Join(t.TempDir(), "argv")
	e := host.New(newFakeBlobStore(), host.WithClaudePath(fakeClaudeBin), host.WithEnv(baseEnv("FAKECLAUDE_ARGV_OUT="+marker)), host.WithFencedHome(home))
	input := core.StepInput{WorkDir: t.TempDir(), RunID: "r", AttemptID: "a", StepID: "0/run_agent"}
	grant := grantFor(t, home, core.StepInput{RunID: "r", AttemptID: "a", StepID: "1/run_agent"})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := e.RunGranted(ctx, input, grant); !errors.Is(err, host.ErrFencedStartup) {
		t.Fatalf("RunGranted error = %v, want ErrFencedStartup", err)
	}
	if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("agent ran despite a grant naming a different step: %v", statErr)
	}
}

// TestRunGrantedRejectsGrantForADifferentAttempt proves a grant minted
// for one attempt never authorizes a launch for a different attempt,
// even naming the identical run and step.
func TestRunGrantedRejectsGrantForADifferentAttempt(t *testing.T) {
	home := t.TempDir()
	marker := filepath.Join(t.TempDir(), "argv")
	e := host.New(newFakeBlobStore(), host.WithClaudePath(fakeClaudeBin), host.WithEnv(baseEnv("FAKECLAUDE_ARGV_OUT="+marker)), host.WithFencedHome(home))
	input := core.StepInput{WorkDir: t.TempDir(), RunID: "r", AttemptID: "a", StepID: "0/run_agent"}
	grant := grantFor(t, home, core.StepInput{RunID: "r", AttemptID: "other-attempt", StepID: "0/run_agent"})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := e.RunGranted(ctx, input, grant); !errors.Is(err, host.ErrFencedStartup) {
		t.Fatalf("RunGranted error = %v, want ErrFencedStartup", err)
	}
	if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("agent ran despite a grant naming a different attempt: %v", statErr)
	}
}

// TestRunGrantedRejectsStaleGrantAfterGenerationNeverBound proves a grant
// whose claimed generation was never actually, durably bound for this
// attempt -- the "prelaunch check never ran, or failed" case -- is
// refused even though its run/attempt/step fields are exactly right: the
// grant exists only in the caller's memory, not on disk, and RunGranted
// must independently see that before trusting it.
func TestRunGrantedRejectsStaleGrantAfterGenerationNeverBound(t *testing.T) {
	home := t.TempDir()
	marker := filepath.Join(t.TempDir(), "argv")
	e := host.New(newFakeBlobStore(), host.WithClaudePath(fakeClaudeBin), host.WithEnv(baseEnv("FAKECLAUDE_ARGV_OUT="+marker)), host.WithFencedHome(home))
	input := core.StepInput{WorkDir: t.TempDir(), RunID: "r", AttemptID: "never-bound", StepID: "0/run_agent"}
	// Fabricate a grant without ever calling BindGeneration for this
	// attempt: the directory under home has no generation file at all.
	grant, err := ownership.MintStepGrant(input.RunID, input.AttemptID, input.StepID, 12345)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := e.RunGranted(ctx, input, grant); !errors.Is(err, host.ErrFencedStartup) {
		t.Fatalf("RunGranted error = %v, want ErrFencedStartup", err)
	}
	if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("agent ran despite a generation that was never durably bound: %v", statErr)
	}
}

// TestRunGrantedRejectsZeroValueGrant proves the zero-value StepGrant --
// what any caller gets if it forgets to mint one -- never authorizes a
// launch.
func TestRunGrantedRejectsZeroValueGrant(t *testing.T) {
	home := t.TempDir()
	marker := filepath.Join(t.TempDir(), "argv")
	e := host.New(newFakeBlobStore(), host.WithClaudePath(fakeClaudeBin), host.WithEnv(baseEnv("FAKECLAUDE_ARGV_OUT="+marker)), host.WithFencedHome(home))
	input := core.StepInput{WorkDir: t.TempDir(), RunID: "r", AttemptID: "a", StepID: "0/run_agent"}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := e.RunGranted(ctx, input, ownership.StepGrant{}); !errors.Is(err, host.ErrFencedStartup) {
		t.Fatalf("RunGranted error = %v, want ErrFencedStartup", err)
	}
	if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("agent ran despite an empty grant: %v", statErr)
	}
}

// TestRunGrantedSucceedsThenRejectsADuplicateCall proves a valid grant
// authorizes its own exact launch exactly once: a second RunGranted call
// for the identical run/attempt/step/generation -- the duplicate-call
// case, e.g. a caller retrying after losing track of whether the first
// call actually started -- fails rather than running the agent again,
// because the launch directory's own ownership record already exists.
func TestRunGrantedSucceedsThenRejectsADuplicateCall(t *testing.T) {
	home := t.TempDir()
	blobs := newFakeBlobStore()
	script := writeScript(t, fakeScript{Lines: []string{`{"type":"result","is_error":false}`}})
	e := host.New(blobs, host.WithClaudePath(fakeClaudeBin), host.WithEnv(baseEnv("FAKECLAUDE_SCRIPT="+script)), host.WithFencedHome(home))
	input := core.StepInput{WorkDir: t.TempDir(), RunID: "r", AttemptID: "dup", StepID: "0/run_agent"}
	grant := grantFor(t, home, input)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	result, err := e.RunGranted(ctx, input, grant)
	if err != nil || result.Status != core.StepSucceeded {
		t.Fatalf("first RunGranted: result=%+v err=%v", result, err)
	}

	input.WorkDir = t.TempDir()
	if _, err := e.RunGranted(ctx, input, grant); err == nil {
		t.Fatal("second RunGranted with the identical grant succeeded; want a replay/duplicate-call rejection")
	}
}

// TestRunGrantedAuthorizesTwoDistinctStepsOfOneAttempt proves a grant
// minted for each exact step of a multi-stage attempt authorizes that
// step and only that step: two calls, each with its own correctly-scoped
// grant, both succeed and leave distinct ownership evidence.
func TestRunGrantedAuthorizesTwoDistinctStepsOfOneAttempt(t *testing.T) {
	home := t.TempDir()
	blobs := newFakeBlobStore()
	script := writeScript(t, fakeScript{Lines: []string{`{"type":"result","is_error":false}`}})
	e := host.New(blobs, host.WithClaudePath(fakeClaudeBin), host.WithEnv(baseEnv("FAKECLAUDE_SCRIPT="+script)), host.WithFencedHome(home))

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, step := range []string{"0/run_agent", "1/run_agent"} {
		input := core.StepInput{WorkDir: t.TempDir(), RunID: "r", AttemptID: "multi-stage", StepID: step}
		grant := grantFor(t, home, input)
		result, err := e.RunGranted(ctx, input, grant)
		if err != nil || result.Status != core.StepSucceeded {
			t.Fatalf("RunGranted(%s): result=%+v err=%v", step, result, err)
		}
	}

	dir0, err := ownership.LaunchDir(home, "multi-stage", "0/run_agent")
	if err != nil {
		t.Fatal(err)
	}
	dir1, err := ownership.LaunchDir(home, "multi-stage", "1/run_agent")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir0); err != nil {
		t.Fatalf("stage 0 left no ownership evidence: %v", err)
	}
	if _, err := os.Stat(dir1); err != nil {
		t.Fatalf("stage 1 left no ownership evidence: %v", err)
	}
}
