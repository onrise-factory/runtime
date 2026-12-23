package host_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/engine"
	"github.com/onrise-factory/runtime/internal/executor/host"
	"github.com/onrise-factory/runtime/internal/ownership"
	"github.com/onrise-factory/runtime/internal/store/sqlite"
)

// admissionCapture is a core.Executor that asks the real
// *engine.Engine for one genuine Engine.AdmitStepLaunch grant, using
// the exact ctx the engine itself dispatched -- the only place a
// genuine engine.Admission can be minted, since its fields are
// unexported with no public constructor. This package's own tests
// have no other way to exercise RunAdmitted against a real,
// unforgeable admission instead of a stand-in.
type admissionCapture struct {
	baseCommit string
	eng        *engine.Engine
	admission  engine.Admission
	admitErr   error
}

func (c *admissionCapture) Run(ctx context.Context, input core.StepInput) (core.StepResult, error) {
	c.admission, c.admitErr = c.eng.AdmitStepLaunch(ctx, input.RunID, input.AttemptID, c.baseCommit, input.StepID)
	return core.StepResult{Status: core.StepSucceeded}, nil
}

// realAdmission drives one genuine run/attempt through a real
// sqlite-backed *engine.Engine far enough to mint one real
// Engine.AdmitStepLaunch grant for the engine's own default step
// ("run_agent"), then returns it together with the attempt ID it
// names. It deliberately never calls RunAdmitted itself: tests decide
// what to do with the real admission they get back.
func realAdmission(t *testing.T, home, runID, baseCommit string) (engine.Admission, string) {
	t.Helper()
	store, err := sqlite.Open(context.Background(), sqlite.WithRoot(home))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC(), BaseCommit: baseCommit}
	capture := &admissionCapture{baseCommit: baseCommit}
	// WithPrelaunchCheck mirrors exactly what Pipeline.Run itself wires
	// (internal/pipeline/pipeline.go) before any real dispatch: without
	// a durably bound generation, AdmitStepLaunch's own live check (see
	// internal/engine/admission.go) refuses every admission outright --
	// this is not a stand-in for that check, it is the same one real
	// callers rely on.
	eng, err := engine.Open(context.Background(), home, store, capture, engine.WithPrelaunchCheck(func() error {
		_, err := ownership.BindGeneration(home, string(attempt.ID))
		return err
	}))
	if err != nil {
		t.Fatalf("engine.Open: %v", err)
	}
	t.Cleanup(func() { _ = eng.Close() })
	capture.eng = eng
	run := core.Run{ID: runID, Factory: "example", State: core.RunQueued, CreatedAt: time.Now().UTC(), Version: 1}
	if err := store.WithTx(context.Background(), func(tx core.StoreTx) error { return tx.CreateRun(context.Background(), run) }); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(home, "worktrees", runID), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(context.Background(), runID, attempt, ""); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if capture.admitErr != nil {
		t.Fatalf("AdmitStepLaunch: %v", capture.admitErr)
	}
	return capture.admission, string(attempt.ID)
}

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

func managedExecutor(blobs core.BlobStore, home string, opts ...host.Option) *host.Executor {
	base := []host.Option{host.WithClaudePath(fakeClaudeBin), host.WithFencedHome(home), host.WithManagedHost()}
	return host.New(blobs, append(base, opts...)...)
}

// TestRunAdmitted_GenuineEngineAdmissionRecordsCompletion proves
// Factory #100's activation end to end at the host layer, against a
// real, engine-issued admission rather than a stand-in: a clean agent
// exit through RunAdmitted leaves a genuine ownership.Complete record
// at this exact step's own launch directory, bound to the real
// admission's own generation.
func TestRunAdmitted_GenuineEngineAdmissionRecordsCompletion(t *testing.T) {
	home := t.TempDir()
	admission, attemptID := realAdmission(t, home, "run1", "base1")
	blobs := newFakeBlobStore()
	script := writeScript(t, fakeScript{Lines: []string{`{"type":"result","is_error":false}`}})
	e := managedExecutor(blobs, home, host.WithEnv(baseEnv("FAKECLAUDE_SCRIPT="+script)))
	input := core.StepInput{WorkDir: filepath.Join(home, "worktrees", "run1"), Prompt: "admitted prompt", RunID: "run1", StepID: admission.Step(), AttemptID: attemptID}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	result, err := e.RunAdmitted(ctx, input, admission)
	if err != nil || result.Status != core.StepSucceeded {
		t.Fatalf("RunAdmitted = %+v, %v", result, err)
	}
	record := readLaunchRecord(t, home, attemptID, admission.Step())
	if record.Phase != ownership.Complete || record.Generation != admission.Generation() {
		t.Fatalf("launch record = %+v, want phase=complete generation=%d", record, admission.Generation())
	}
}

// TestRunAdmitted_RecordsCompletionEvenWhenCLIReportsFailure proves
// genuine completion is about the process's own confirmed lifecycle,
// never the agent's own task-level verdict: the CLI reports a failed
// result, yet the process still exited cleanly and cleanup was
// confirmed, so Complete is still the correct evidence for step
// ordering -- "genuinely done", not "succeeded".
func TestRunAdmitted_RecordsCompletionEvenWhenCLIReportsFailure(t *testing.T) {
	home := t.TempDir()
	admission, attemptID := realAdmission(t, home, "run1", "base1")
	blobs := newFakeBlobStore()
	script := writeScript(t, fakeScript{Lines: []string{`{"type":"result","is_error":true}`}})
	e := managedExecutor(blobs, home, host.WithEnv(baseEnv("FAKECLAUDE_SCRIPT="+script)))
	input := core.StepInput{WorkDir: filepath.Join(home, "worktrees", "run1"), Prompt: "admitted prompt", RunID: "run1", StepID: admission.Step(), AttemptID: attemptID}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	result, err := e.RunAdmitted(ctx, input, admission)
	if err != nil || result.Status != core.StepFailed {
		t.Fatalf("RunAdmitted = %+v, %v, want a clean StepFailed", result, err)
	}
	record := readLaunchRecord(t, home, attemptID, admission.Step())
	if record.Phase != ownership.Complete || record.Generation != admission.Generation() {
		t.Fatalf("launch record = %+v, want phase=complete generation=%d", record, admission.Generation())
	}
}

// TestRunAdmitted_RefusesZeroValueAdmission proves the zero value --
// the only engine.Admission a caller outside internal/engine can ever
// produce -- is refused outright, before any write.
func TestRunAdmitted_RefusesZeroValueAdmission(t *testing.T) {
	home := t.TempDir()
	marker := filepath.Join(t.TempDir(), "argv")
	e := managedExecutor(newFakeBlobStore(), home, host.WithEnv(baseEnv("FAKECLAUDE_ARGV_OUT="+marker)))
	input := core.StepInput{WorkDir: t.TempDir(), RunID: "r", StepID: "run_agent", AttemptID: "a"}
	if _, err := e.RunAdmitted(context.Background(), input, engine.Admission{}); !errors.Is(err, host.ErrAdmissionNotHonored) {
		t.Fatalf("RunAdmitted error = %v, want ErrAdmissionNotHonored", err)
	}
	if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("agent ran despite a zero-value admission: %v", statErr)
	}
}

// TestRunAdmitted_RefusesMismatchedStepAttemptOrRun proves RunAdmitted
// never trusts input alone: a genuine admission, paired with an input
// that disagrees with it on step, attempt or run, is refused outright
// -- the admission only ever authorizes the exact triple it was
// minted for.
func TestRunAdmitted_RefusesMismatchedStepAttemptOrRun(t *testing.T) {
	home := t.TempDir()
	admission, attemptID := realAdmission(t, home, "run1", "base1")
	marker := filepath.Join(t.TempDir(), "argv")
	e := managedExecutor(newFakeBlobStore(), home, host.WithEnv(baseEnv("FAKECLAUDE_ARGV_OUT="+marker)))
	base := core.StepInput{WorkDir: filepath.Join(home, "worktrees", "run1"), RunID: "run1", StepID: admission.Step(), AttemptID: attemptID}
	cases := map[string]core.StepInput{
		"step":    {WorkDir: base.WorkDir, RunID: base.RunID, StepID: "other_step", AttemptID: base.AttemptID},
		"attempt": {WorkDir: base.WorkDir, RunID: base.RunID, StepID: base.StepID, AttemptID: "other-attempt"},
		"run":     {WorkDir: base.WorkDir, RunID: "other-run", StepID: base.StepID, AttemptID: base.AttemptID},
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := e.RunAdmitted(context.Background(), input, admission); !errors.Is(err, host.ErrAdmissionNotHonored) {
				t.Fatalf("RunAdmitted error = %v, want ErrAdmissionNotHonored", err)
			}
		})
	}
	if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("agent ran despite every mismatched case: %v", statErr)
	}
}

// TestRunAdmitted_RefusesStaleGeneration proves a real admission is
// re-checked against live state, not trusted on its own say-so: once
// the durably bound generation for this attempt changes underneath
// it (simulated here by removing the published generation file and
// minting a fresh one, exactly as a future rebind would), the
// original admission -- still carrying the old value -- is refused.
func TestRunAdmitted_RefusesStaleGeneration(t *testing.T) {
	home := t.TempDir()
	admission, attemptID := realAdmission(t, home, "run1", "base1")
	if err := os.Remove(ownership.GenerationFile(home, attemptID)); err != nil {
		t.Fatal(err)
	}
	newGeneration, err := ownership.BindGeneration(home, attemptID)
	if err != nil {
		t.Fatal(err)
	}
	if newGeneration == admission.Generation() {
		t.Fatal("rebinding produced the same generation; test setup did not actually go stale")
	}
	marker := filepath.Join(t.TempDir(), "argv")
	e := managedExecutor(newFakeBlobStore(), home, host.WithEnv(baseEnv("FAKECLAUDE_ARGV_OUT="+marker)))
	input := core.StepInput{WorkDir: filepath.Join(home, "worktrees", "run1"), RunID: "run1", StepID: admission.Step(), AttemptID: attemptID}
	if _, err := e.RunAdmitted(context.Background(), input, admission); !errors.Is(err, host.ErrAdmissionNotHonored) {
		t.Fatalf("RunAdmitted error = %v, want ErrAdmissionNotHonored", err)
	}
	if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("agent ran despite a stale generation: %v", statErr)
	}
}

// TestRunAdmitted_RefusesWhenLaunchEvidenceAlreadyExists proves the
// pre-write duplicate/already-consumed guard: when this exact step's
// own launch directory already holds any entry at all -- this same
// admission already consumed, a racing duplicate, or a directory a
// fencing path already touched -- RunAdmitted refuses before any
// write, never silently reusing or overwriting it.
func TestRunAdmitted_RefusesWhenLaunchEvidenceAlreadyExists(t *testing.T) {
	home := t.TempDir()
	admission, attemptID := realAdmission(t, home, "run1", "base1")
	dir, err := ownership.LaunchDir(home, attemptID, admission.Step())
	if err != nil {
		t.Fatal(err)
	}
	if err := ownership.EnsureDir(home, dir); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "argv")
	e := managedExecutor(newFakeBlobStore(), home, host.WithEnv(baseEnv("FAKECLAUDE_ARGV_OUT="+marker)))
	input := core.StepInput{WorkDir: filepath.Join(home, "worktrees", "run1"), RunID: "run1", StepID: admission.Step(), AttemptID: attemptID}
	if _, err := e.RunAdmitted(context.Background(), input, admission); !errors.Is(err, host.ErrAdmissionNotHonored) {
		t.Fatalf("RunAdmitted error = %v, want ErrAdmissionNotHonored", err)
	}
	if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("agent ran despite existing launch evidence: %v", statErr)
	}
}

// TestRunAdmitted_RefusesWithoutFencedHome proves RunAdmitted never
// falls back to an unfenced launch when this Executor was never given
// WithFencedHome: there is no weaker path for it to downgrade to.
func TestRunAdmitted_RefusesWithoutFencedHome(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "argv")
	e := host.New(newFakeBlobStore(), host.WithClaudePath(fakeClaudeBin), host.WithEnv(baseEnv("FAKECLAUDE_ARGV_OUT="+marker)))
	input := core.StepInput{WorkDir: t.TempDir(), RunID: "r", StepID: "run_agent", AttemptID: "a"}
	if _, err := e.RunAdmitted(context.Background(), input, engine.Admission{}); !errors.Is(err, host.ErrAdmissionNotHonored) {
		t.Fatalf("RunAdmitted error = %v, want ErrAdmissionNotHonored", err)
	}
	if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("agent ran despite no WithFencedHome: %v", statErr)
	}
}

// TestRun_RefusesOnManagedHost proves WithManagedHost closes off the
// one remaining alternate launch path: an Executor built for the
// genuine managed host only ever launches through RunAdmitted. Run
// itself refuses immediately, before resolving claude or starting any
// process, with no downgrade to its own self-deriving fenced path.
func TestRun_RefusesOnManagedHost(t *testing.T) {
	home := t.TempDir()
	marker := filepath.Join(t.TempDir(), "argv")
	e := managedExecutor(newFakeBlobStore(), home, host.WithEnv(baseEnv("FAKECLAUDE_ARGV_OUT="+marker)))
	input := core.StepInput{WorkDir: t.TempDir(), RunID: "r", StepID: "run_agent", AttemptID: "a"}
	if _, err := e.Run(context.Background(), input); !errors.Is(err, host.ErrManagedHost) {
		t.Fatalf("Run error = %v, want ErrManagedHost", err)
	}
	if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("agent ran despite WithManagedHost: %v", statErr)
	}
}
