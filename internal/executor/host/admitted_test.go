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

// fakeAdmission satisfies host.Admission without depending on
// internal/engine: this package's own tests exercise RunAdmitted's
// contract directly, independent of how a real engine.Admission is
// produced.
type fakeAdmission struct {
	generation uint64
	step       string
}

func (a fakeAdmission) Generation() uint64 { return a.generation }
func (a fakeAdmission) Step() string       { return a.step }

func readLaunchRecord(t *testing.T, home, attempt, step string) ownership.Record {
	t.Helper()
	dir, err := ownership.LaunchDir(home, attempt, step)
	if err != nil {
		t.Fatalf("LaunchDir: %v", err)
	}
	lock, err := ownership.AcquireReadOnly(context.Background(), dir)
	if err != nil {
		t.Fatalf("AcquireReadOnly: %v", err)
	}
	defer func() { _ = lock.Close() }()
	record, err := lock.Read()
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	return record
}

// TestRunAdmitted_RecordsGenuineCompletionOnCleanExit proves Factory
// #100's activation end to end at the host layer: a successful, clean
// agent exit through RunAdmitted leaves a genuine ownership.Complete
// record at this exact step's own launch directory, bound to the
// admission's own generation -- the evidence a later
// Engine.AdmitStepLaunch for the next step in this attempt's canonical
// order needs to find, never invented by this call itself.
func TestRunAdmitted_RecordsGenuineCompletionOnCleanExit(t *testing.T) {
	home := t.TempDir()
	blobs := newFakeBlobStore()
	script := writeScript(t, fakeScript{Lines: []string{`{"type":"result","is_error":false}`}})
	e := host.New(blobs, host.WithClaudePath(fakeClaudeBin), host.WithEnv(baseEnv("FAKECLAUDE_SCRIPT="+script)), host.WithFencedHome(home))
	input := core.StepInput{WorkDir: t.TempDir(), Prompt: "admitted prompt", RunID: "r", StepID: "0/run_agent", AttemptID: "a"}
	admission := fakeAdmission{generation: 7, step: "0/run_agent"}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	result, err := e.RunAdmitted(ctx, input, admission)
	if err != nil || result.Status != core.StepSucceeded {
		t.Fatalf("RunAdmitted = %+v, %v", result, err)
	}
	record := readLaunchRecord(t, home, "a", "0/run_agent")
	if record.Phase != ownership.Complete || record.Generation != 7 {
		t.Fatalf("launch record = %+v, want phase=complete generation=7", record)
	}
}

// TestRunAdmitted_RecordsCompletionEvenWhenCLIReportsFailure proves
// genuine completion is about the process's own confirmed lifecycle,
// never the agent's own task-level verdict: the CLI reports a failed
// result, yet the process still exited cleanly and cleanup was
// confirmed, so Complete is still the correct evidence for step
// ordering -- "genuinely done", not "succeeded". It is never, on its
// own, proof that nothing crashed; that is Engine.Recover's own
// separate, independent drain-proof concern.
func TestRunAdmitted_RecordsCompletionEvenWhenCLIReportsFailure(t *testing.T) {
	home := t.TempDir()
	blobs := newFakeBlobStore()
	script := writeScript(t, fakeScript{Lines: []string{`{"type":"result","is_error":true}`}})
	e := host.New(blobs, host.WithClaudePath(fakeClaudeBin), host.WithEnv(baseEnv("FAKECLAUDE_SCRIPT="+script)), host.WithFencedHome(home))
	input := core.StepInput{WorkDir: t.TempDir(), Prompt: "admitted prompt", RunID: "r", StepID: "0/run_agent", AttemptID: "a"}
	admission := fakeAdmission{generation: 3, step: "0/run_agent"}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	result, err := e.RunAdmitted(ctx, input, admission)
	if err != nil || result.Status != core.StepFailed {
		t.Fatalf("RunAdmitted = %+v, %v, want a clean StepFailed", result, err)
	}
	record := readLaunchRecord(t, home, "a", "0/run_agent")
	if record.Phase != ownership.Complete || record.Generation != 3 {
		t.Fatalf("launch record = %+v, want phase=complete generation=3", record)
	}
}

// TestRunAdmitted_RefusesStepMismatch proves RunAdmitted never trusts
// input.StepID alone: an admission minted for a different step is
// refused before buildCmd ever runs, with no fallback to an unfenced
// or self-deriving launch.
func TestRunAdmitted_RefusesStepMismatch(t *testing.T) {
	home := t.TempDir()
	marker := filepath.Join(t.TempDir(), "argv")
	e := host.New(newFakeBlobStore(), host.WithClaudePath(fakeClaudeBin), host.WithEnv(baseEnv("FAKECLAUDE_ARGV_OUT="+marker)), host.WithFencedHome(home))
	input := core.StepInput{WorkDir: t.TempDir(), RunID: "r", StepID: "0/run_agent", AttemptID: "a"}
	admission := fakeAdmission{generation: 1, step: "1/run_agent"}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := e.RunAdmitted(ctx, input, admission); !errors.Is(err, host.ErrAdmissionNotHonored) {
		t.Fatalf("RunAdmitted error = %v, want ErrAdmissionNotHonored", err)
	}
	if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("agent ran despite a step-mismatched admission: %v", statErr)
	}
}

// TestRunAdmitted_RefusesWithoutFencedHome proves RunAdmitted never
// falls back to an unfenced launch when this Executor was never given
// WithFencedHome: there is no weaker path for it to downgrade to.
func TestRunAdmitted_RefusesWithoutFencedHome(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "argv")
	e := host.New(newFakeBlobStore(), host.WithClaudePath(fakeClaudeBin), host.WithEnv(baseEnv("FAKECLAUDE_ARGV_OUT="+marker)))
	input := core.StepInput{WorkDir: t.TempDir(), RunID: "r", StepID: "0/run_agent", AttemptID: "a"}
	admission := fakeAdmission{generation: 1, step: "0/run_agent"}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := e.RunAdmitted(ctx, input, admission); !errors.Is(err, host.ErrAdmissionNotHonored) {
		t.Fatalf("RunAdmitted error = %v, want ErrAdmissionNotHonored", err)
	}
	if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("agent ran despite no WithFencedHome: %v", statErr)
	}
}

// TestRunAdmitted_SuccessiveStepsEachGetTheirOwnLaunchDirectory proves
// two genuine, successive RunAdmitted calls for the same attempt -- the
// shape Engine.AdmitStepLaunch's own step-ordering check requires --
// each leave their own step's Complete record, under the exact
// generation their own admission carried, never colliding with or
// overwriting the other's.
func TestRunAdmitted_SuccessiveStepsEachGetTheirOwnLaunchDirectory(t *testing.T) {
	home := t.TempDir()
	blobs := newFakeBlobStore()
	script := writeScript(t, fakeScript{Lines: []string{`{"type":"result","is_error":false}`}})
	e := host.New(blobs, host.WithClaudePath(fakeClaudeBin), host.WithEnv(baseEnv("FAKECLAUDE_SCRIPT="+script)), host.WithFencedHome(home))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for _, step := range []string{"0/run_agent", "1/run_agent"} {
		input := core.StepInput{WorkDir: t.TempDir(), Prompt: "p-" + step, RunID: "r", StepID: step, AttemptID: "a"}
		result, err := e.RunAdmitted(ctx, input, fakeAdmission{generation: 9, step: step})
		if err != nil || result.Status != core.StepSucceeded {
			t.Fatalf("RunAdmitted(%s) = %+v, %v", step, result, err)
		}
	}
	for _, step := range []string{"0/run_agent", "1/run_agent"} {
		record := readLaunchRecord(t, home, "a", step)
		if record.Phase != ownership.Complete || record.Generation != 9 {
			t.Fatalf("step %s record = %+v, want phase=complete generation=9", step, record)
		}
	}
}
