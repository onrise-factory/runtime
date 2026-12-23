package host_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/engine"
	"github.com/onrise-factory/runtime/internal/executor/host"
	"github.com/onrise-factory/runtime/internal/ownership"
	"github.com/onrise-factory/runtime/internal/store/sqlite"
)

// funcExecutor adapts a plain function to core.Executor, so each test
// below can supply its own one-shot dispatch body without a separate
// named type per test.
type funcExecutor func(context.Context, core.StepInput) (core.StepResult, error)

func (f funcExecutor) Run(ctx context.Context, input core.StepInput) (core.StepResult, error) {
	return f(ctx, input)
}

// startDispatch drives one genuine run/attempt through a real
// sqlite-backed *engine.Engine, with run as this attempt's one
// dispatched core.Executor.Run body -- called from directly inside
// the engine's own live dispatch, the only place a genuine
// AdmitStepLaunch call can ever be honored. setup, when non-nil, runs
// after the attempt ID is minted but before the engine ever starts,
// so a test can plant launch-directory state ahead of the dispatch it
// is about to drive. The generation is durably bound first, exactly
// as Pipeline.Run itself binds it (internal/pipeline/pipeline.go),
// before engine.Start ever dispatches run.
func startDispatch(t *testing.T, home, runID, baseCommit string, setup func(attemptID string), run func(ctx context.Context, eng *engine.Engine, input core.StepInput) (core.StepResult, error)) (*engine.Engine, string) {
	t.Helper()
	store, err := sqlite.Open(context.Background(), sqlite.WithRoot(home))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC(), BaseCommit: baseCommit}
	if setup != nil {
		setup(string(attempt.ID))
	}
	var eng *engine.Engine
	exec := funcExecutor(func(ctx context.Context, input core.StepInput) (core.StepResult, error) {
		return run(ctx, eng, input)
	})
	eng, err = engine.Open(context.Background(), home, store, exec, engine.WithPrelaunchCheck(func() error {
		_, err := ownership.BindGeneration(home, string(attempt.ID))
		return err
	}))
	if err != nil {
		t.Fatalf("engine.Open: %v", err)
	}
	t.Cleanup(func() { _ = eng.Close() })
	runRow := core.Run{ID: runID, Factory: "example", State: core.RunQueued, CreatedAt: time.Now().UTC(), Version: 1}
	if err := store.WithTx(context.Background(), func(tx core.StoreTx) error { return tx.CreateRun(context.Background(), runRow) }); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(home, "worktrees", runID), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(context.Background(), runID, attempt, ""); err != nil {
		t.Fatalf("Start: %v", err)
	}
	return eng, string(attempt.ID)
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
// Factory #100's activation end to end at the host layer: called
// from directly inside a real engine's live dispatch, RunAdmitted
// asks that same engine for its own grant and a clean agent exit
// leaves a genuine ownership.Complete record at this exact step's own
// launch directory.
func TestRunAdmitted_GenuineEngineAdmissionRecordsCompletion(t *testing.T) {
	home := t.TempDir()
	blobs := newFakeBlobStore()
	script := writeScript(t, fakeScript{Lines: []string{`{"type":"result","is_error":false}`}})
	exec := managedExecutor(blobs, home, host.WithEnv(baseEnv("FAKECLAUDE_SCRIPT="+script)))
	var result core.StepResult
	var runErr error
	_, attemptID := startDispatch(t, home, "run1", "base1", nil, func(ctx context.Context, eng *engine.Engine, input core.StepInput) (core.StepResult, error) {
		result, runErr = exec.RunAdmitted(ctx, input, eng, "base1")
		return core.StepResult{Status: core.StepSucceeded}, nil
	})
	if runErr != nil || result.Status != core.StepSucceeded {
		t.Fatalf("RunAdmitted = %+v, %v", result, runErr)
	}
	record := readLaunchRecord(t, home, attemptID, "run_agent")
	if record.Phase != ownership.Complete {
		t.Fatalf("launch record = %+v, want phase=complete", record)
	}
}

// TestRunAdmitted_RecordsCompletionEvenWhenCLIReportsFailure proves
// genuine completion is about the process's own confirmed lifecycle,
// never the agent's own task-level verdict.
func TestRunAdmitted_RecordsCompletionEvenWhenCLIReportsFailure(t *testing.T) {
	home := t.TempDir()
	blobs := newFakeBlobStore()
	script := writeScript(t, fakeScript{Lines: []string{`{"type":"result","is_error":true}`}})
	exec := managedExecutor(blobs, home, host.WithEnv(baseEnv("FAKECLAUDE_SCRIPT="+script)))
	var result core.StepResult
	var runErr error
	_, attemptID := startDispatch(t, home, "run1", "base1", nil, func(ctx context.Context, eng *engine.Engine, input core.StepInput) (core.StepResult, error) {
		result, runErr = exec.RunAdmitted(ctx, input, eng, "base1")
		return core.StepResult{Status: core.StepSucceeded}, nil
	})
	if runErr != nil || result.Status != core.StepFailed {
		t.Fatalf("RunAdmitted = %+v, %v, want a clean StepFailed", result, runErr)
	}
	record := readLaunchRecord(t, home, attemptID, "run_agent")
	if record.Phase != ownership.Complete {
		t.Fatalf("launch record = %+v, want phase=complete", record)
	}
}

// TestRunAdmitted_RefusesWithoutFencedHome proves RunAdmitted never
// falls back to an unfenced launch when this Executor was never given
// WithFencedHome -- checked before admitter is even consulted, so a
// nil admitter here is still safe.
func TestRunAdmitted_RefusesWithoutFencedHome(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "argv")
	e := host.New(newFakeBlobStore(), host.WithClaudePath(fakeClaudeBin), host.WithEnv(baseEnv("FAKECLAUDE_ARGV_OUT="+marker)))
	input := core.StepInput{WorkDir: t.TempDir(), RunID: "r", StepID: "run_agent", AttemptID: "a"}
	if _, err := e.RunAdmitted(context.Background(), input, nil, "base1"); !errors.Is(err, host.ErrAdmissionNotHonored) {
		t.Fatalf("RunAdmitted error = %v, want ErrAdmissionNotHonored", err)
	}
	if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("agent ran despite no WithFencedHome: %v", statErr)
	}
}

// TestRunAdmitted_RefusesWrongHome proves RunAdmitted refuses before
// ever asking admitter, when admitter's own home does not match this
// Executor's own WithFencedHome -- closing a grant that happens to
// verify against a different, independently bound home.
func TestRunAdmitted_RefusesWrongHome(t *testing.T) {
	engineHome := t.TempDir()
	wrongHome := t.TempDir()
	marker := filepath.Join(t.TempDir(), "argv")
	exec := managedExecutor(newFakeBlobStore(), wrongHome, host.WithEnv(baseEnv("FAKECLAUDE_ARGV_OUT="+marker)))
	var runErr error
	startDispatch(t, engineHome, "run1", "base1", nil, func(ctx context.Context, eng *engine.Engine, input core.StepInput) (core.StepResult, error) {
		_, runErr = exec.RunAdmitted(ctx, input, eng, "base1")
		return core.StepResult{Status: core.StepSucceeded}, nil
	})
	if !errors.Is(runErr, host.ErrAdmissionNotHonored) {
		t.Fatalf("RunAdmitted error = %v, want ErrAdmissionNotHonored", runErr)
	}
	if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("agent ran despite a mismatched home: %v", statErr)
	}
}

// TestRunAdmitted_RefusesWhenLaunchEvidenceAlreadyExists proves the
// pre-write duplicate/already-consumed guard: when this exact step's
// own launch directory already holds any entry at all, AdmitStepLaunch
// itself refuses, and RunAdmitted starts no process.
func TestRunAdmitted_RefusesWhenLaunchEvidenceAlreadyExists(t *testing.T) {
	home := t.TempDir()
	marker := filepath.Join(t.TempDir(), "argv")
	exec := managedExecutor(newFakeBlobStore(), home, host.WithEnv(baseEnv("FAKECLAUDE_ARGV_OUT="+marker)))
	var runErr error
	startDispatch(t, home, "run1", "base1", func(attemptID string) {
		dir, err := ownership.LaunchDir(home, attemptID, "run_agent")
		if err != nil {
			t.Fatal(err)
		}
		if err := ownership.EnsureDir(home, dir); err != nil {
			t.Fatal(err)
		}
	}, func(ctx context.Context, eng *engine.Engine, input core.StepInput) (core.StepResult, error) {
		_, runErr = exec.RunAdmitted(ctx, input, eng, "base1")
		return core.StepResult{Status: core.StepSucceeded}, nil
	})
	if !errors.Is(runErr, host.ErrAdmissionNotHonored) {
		t.Fatalf("RunAdmitted error = %v, want ErrAdmissionNotHonored", runErr)
	}
	if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("agent ran despite existing launch evidence: %v", statErr)
	}
}

// TestRunAdmitted_RefusesWhenDispatchAlreadyEnded proves "retaining a
// grant until after dispatch must fail closed": this test retains the
// exact ctx and input the live dispatch handed its closure, lets that
// dispatch return (deleting this attempt's stepExecs entry), and only
// then calls RunAdmitted -- out of band, after the one dispatch that
// could ever honor it has ended. RunAdmitted must still refuse, never
// having been given a separate grant to retain in the first place: it
// asks admitter itself, right then, and admitter's own AdmitStepLaunch
// (internal/engine/admission.go) refuses a ctx whose dispatch token no
// longer has a live stepExecs entry.
func TestRunAdmitted_RefusesWhenDispatchAlreadyEnded(t *testing.T) {
	home := t.TempDir()
	marker := filepath.Join(t.TempDir(), "argv")
	exec := managedExecutor(newFakeBlobStore(), home, host.WithEnv(baseEnv("FAKECLAUDE_ARGV_OUT="+marker)))
	var capturedCtx context.Context
	var capturedInput core.StepInput
	eng, _ := startDispatch(t, home, "run1", "base1", nil, func(ctx context.Context, _ *engine.Engine, input core.StepInput) (core.StepResult, error) {
		capturedCtx, capturedInput = ctx, input
		return core.StepResult{Status: core.StepSucceeded}, nil
	})
	if _, err := exec.RunAdmitted(capturedCtx, capturedInput, eng, "base1"); !errors.Is(err, host.ErrAdmissionNotHonored) {
		t.Fatalf("RunAdmitted error = %v, want ErrAdmissionNotHonored", err)
	}
	if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("agent ran despite dispatch having already ended: %v", statErr)
	}
}

// TestRunAdmitted_ConcurrentDuplicateOnlyOneProceeds proves two
// concurrent uses of the same grant must never both proceed: two
// goroutines, inside the same live dispatch, call RunAdmitted for the
// same run/attempt/step at once. Exactly one reaches a real launch;
// the other is refused by this Executor's own single-use claim before
// it ever asks admitter, resolves claude, or writes metadata.
func TestRunAdmitted_ConcurrentDuplicateOnlyOneProceeds(t *testing.T) {
	home := t.TempDir()
	script := writeScript(t, fakeScript{Lines: []string{`{"type":"result","is_error":false}`}})
	exec := managedExecutor(newFakeBlobStore(), home, host.WithEnv(baseEnv("FAKECLAUDE_SCRIPT="+script)))
	var results [2]core.StepResult
	var errs [2]error
	startDispatch(t, home, "run1", "base1", nil, func(ctx context.Context, eng *engine.Engine, input core.StepInput) (core.StepResult, error) {
		var wg sync.WaitGroup
		wg.Add(2)
		for i := range 2 {
			go func(i int) {
				defer wg.Done()
				results[i], errs[i] = exec.RunAdmitted(ctx, input, eng, "base1")
			}(i)
		}
		wg.Wait()
		return core.StepResult{Status: core.StepSucceeded}, nil
	})
	succeeded, refused := 0, 0
	for i := range 2 {
		switch {
		case errs[i] == nil && results[i].Status == core.StepSucceeded:
			succeeded++
		case errors.Is(errs[i], host.ErrAdmissionNotHonored):
			refused++
		default:
			t.Fatalf("call %d = %+v, %v, want either a clean success or ErrAdmissionNotHonored", i, results[i], errs[i])
		}
	}
	if succeeded != 1 || refused != 1 {
		t.Fatalf("succeeded=%d refused=%d, want exactly one of each", succeeded, refused)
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
