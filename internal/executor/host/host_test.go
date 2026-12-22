package host_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/executor/host"
	"github.com/onrise-factory/runtime/internal/ownership"
	"github.com/onrise-factory/runtime/internal/procs"
)

// fakeClaudeBin is the path to the fakeclaude binary, built once by
// TestMain.
var fakeClaudeBin, fakeCodexBin string

// testMinter is the one ownership.DispatchMinter this test binary ever
// gets: this package never links internal/engine, so nothing else in
// this binary has claimed ownership.Bootstrap's single grant before
// TestMain does. Individual tests reuse this same Minter -- exactly as
// internal/engine's own process-lifetime Minter is reused across every
// real attempt -- to simulate a genuinely admitted dispatch's proof.
var (
	testMinter   ownership.DispatchMinter
	testMinterOK bool
)

// managedCtx returns ctx stamped with testMinter's dispatch proof for
// attemptID at generation, simulating exactly what internal/engine's
// own trusted dispatch stamps for a real, admitted managed attempt.
func managedCtx(t *testing.T, ctx context.Context, attemptID string, generation uint64) context.Context {
	t.Helper()
	if !testMinterOK {
		t.Fatal("test binary never obtained its own DispatchMinter from ownership.Bootstrap")
	}
	return testMinter.Grant(ctx, attemptID, generation)
}

func TestMain(m *testing.M) {
	testMinter, testMinterOK = ownership.Bootstrap()
	// os.Exit does not run deferred calls, so cleanup must happen
	// explicitly, before exiting, on every path -- not via defer.
	dir, err := os.MkdirTemp("", "fakeclaude")
	if err != nil {
		fmt.Fprintln(os.Stderr, "fakeclaude: creating temp dir:", err)
		os.Exit(1)
	}

	fakeClaudeBin = filepath.Join(dir, "fakeclaude")
	cmd := exec.Command("go", "build", "-o", fakeClaudeBin, "./testdata/fakeclaude") //nolint:gosec // test-only: fixed args building this package's own testdata
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "fakeclaude: build failed:", err)
		_ = os.RemoveAll(dir)
		os.Exit(1)
	}
	fakeCodexBin = filepath.Join(dir, "fakecodex")
	cmd = exec.Command("go", "build", "-o", fakeCodexBin, "./testdata/fakecodex") //nolint:gosec // test fixture
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "fakecodex: build failed:", err)
		_ = os.RemoveAll(dir)
		os.Exit(1)
	}

	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// fakeBlobStore is a minimal in-memory core.BlobStore used only by this
// package's own tests: no real BlobStore implementation is merged yet
// (internal/blob/ does not exist at this worktree's base commit), and
// internal/core/ is otherwise read-only for this task.
type fakeBlobStore struct {
	mu   sync.Mutex
	data map[string][]byte
}

func newFakeBlobStore() *fakeBlobStore {
	return &fakeBlobStore{data: make(map[string][]byte)}
}

func (s *fakeBlobStore) Put(_ context.Context, key string, data io.Reader) error {
	b, err := io.ReadAll(data)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data[key] = b
	return nil
}

func (s *fakeBlobStore) Get(_ context.Context, key string) (io.ReadCloser, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.data[key]
	if !ok {
		return nil, fmt.Errorf("fakeBlobStore: get %q: %w", key, core.ErrNotFound)
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

func (s *fakeBlobStore) Exists(_ context.Context, key string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.data[key]
	return ok, nil
}

// get returns the current bytes stored under key, for test assertions.
func (s *fakeBlobStore) get(key string) ([]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.data[key]
	return b, ok
}

// slowBlobStore wraps a core.BlobStore and sleeps before every Put,
// simulating a real (non-instant) store. This widens the window between
// "data has arrived in the pipe" and "our reader has actually drained
// it," which is exactly the window a premature pipe close needs to lose
// data in: without it, an in-memory fake's Put is so fast the reader is
// almost always back at its next Read call before any racing Wait call
// could possibly close the pipe out from under it.
type slowBlobStore struct {
	core.BlobStore
	delay             time.Duration
	transcriptWritten chan struct{}
}

func (s *slowBlobStore) Put(ctx context.Context, key string, data io.Reader) error {
	time.Sleep(s.delay)
	if err := s.BlobStore.Put(ctx, key, data); err != nil {
		return err
	}
	if s.transcriptWritten != nil && strings.HasSuffix(key, "/transcript.jsonl") {
		select {
		case s.transcriptWritten <- struct{}{}:
		default:
		}
	}
	return nil
}

// fakeScript mirrors testdata/fakeclaude's own fakeScript JSON shape.
type fakeScript struct {
	Lines  []string `json:"lines"`
	Stderr []string `json:"stderr"`
}

func writeScript(t *testing.T, script fakeScript) string {
	t.Helper()
	b, err := json.Marshal(script)
	if err != nil {
		t.Fatalf("marshal script: %v", err)
	}
	path := filepath.Join(t.TempDir(), "script.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatalf("write script: %v", err)
	}
	return path
}

// baseEnv returns the real process environment with each "KEY=VALUE" in
// overrides replacing any existing entry for that key, rather than
// appending a duplicate (which a child process's libc getenv would
// resolve ambiguously depending on which instance it finds first).
func baseEnv(overrides ...string) []string {
	replace := make(map[string]bool, len(overrides))
	for _, kv := range overrides {
		key, _, _ := strings.Cut(kv, "=")
		replace[key] = true
	}
	env := make([]string, 0, len(os.Environ())+len(overrides))
	for _, kv := range os.Environ() {
		if key, _, ok := strings.Cut(kv, "="); ok && replace[key] {
			continue
		}
		env = append(env, kv)
	}
	return append(env, overrides...)
}

func TestRun_Argv(t *testing.T) {
	scriptPath := writeScript(t, fakeScript{Lines: []string{`{"type":"system"}`}})
	argvOut := filepath.Join(t.TempDir(), "argv.txt")
	stdinOut := filepath.Join(t.TempDir(), "stdin.txt")
	cwdOut := filepath.Join(t.TempDir(), "cwd.txt")

	blobs := newFakeBlobStore()
	executor := host.New(blobs,
		host.WithClaudePath(fakeClaudeBin),
		host.WithEnv(baseEnv(
			"FAKECLAUDE_SCRIPT="+scriptPath,
			"FAKECLAUDE_ARGV_OUT="+argvOut,
			"FAKECLAUDE_STDIN_OUT="+stdinOut,
			"FAKECLAUDE_CWD_OUT="+cwdOut,
		)),
	)

	workDir := t.TempDir()
	_, err := executor.Run(context.Background(), core.StepInput{
		WorkDir:   workDir,
		Prompt:    "do the thing",
		RunID:     "run-1",
		StepID:    "step-1",
		AttemptID: "attempt-1",
	})
	if err != nil {
		t.Fatalf("Run() error = %v, want nil", err)
	}

	got, err := os.ReadFile(argvOut) //nolint:gosec // test-only: argvOut is a path this test built itself under t.TempDir()
	if err != nil {
		t.Fatalf("reading argv-out: %v", err)
	}
	wantArgv := []string{"-p", "--output-format", "stream-json", "--verbose"}
	if string(got) != strings.Join(wantArgv, "\n") {
		t.Errorf("argv = %q, want %q", strings.Split(string(got), "\n"), wantArgv)
	}

	gotStdin, err := os.ReadFile(stdinOut) //nolint:gosec // test-only: stdinOut is a path this test built itself under t.TempDir()
	if err != nil {
		t.Fatalf("reading stdin-out: %v", err)
	}
	if string(gotStdin) != "do the thing" {
		t.Errorf("stdin = %q, want %q", string(gotStdin), "do the thing")
	}

	gotCwd, err := os.ReadFile(cwdOut) //nolint:gosec // test-only: cwdOut is a path this test built itself under t.TempDir()
	if err != nil {
		t.Fatalf("reading cwd-out: %v", err)
	}
	wantCwd, err := filepath.EvalSymlinks(workDir)
	if err != nil {
		t.Fatalf("resolving workDir: %v", err)
	}
	gotCwdResolved, err := filepath.EvalSymlinks(string(gotCwd))
	if err != nil {
		t.Fatalf("resolving observed cwd: %v", err)
	}
	if gotCwdResolved != wantCwd {
		t.Errorf("cwd = %q, want %q", gotCwdResolved, wantCwd)
	}
}

// TestRun_Argv_SettingsFlagWhenSettingsRootSet covers AC5: with
// WithSettingsRoot given, Run writes a per-run settings file outside
// the worktree and appends "--settings <path>" to the recorded argv.
func TestRun_Argv_SettingsFlagWhenSettingsRootSet(t *testing.T) {
	scriptPath := writeScript(t, fakeScript{Lines: []string{`{"type":"system"}`}})
	argvOut := filepath.Join(t.TempDir(), "argv.txt")
	settingsRoot := t.TempDir()

	blobs := newFakeBlobStore()
	executor := host.New(blobs,
		host.WithClaudePath(fakeClaudeBin),
		host.WithSettingsRoot(settingsRoot),
		host.WithEnv(baseEnv(
			"FAKECLAUDE_SCRIPT="+scriptPath,
			"FAKECLAUDE_ARGV_OUT="+argvOut,
		)),
	)

	workDir := t.TempDir()
	_, err := executor.Run(context.Background(), core.StepInput{
		WorkDir:   workDir,
		Prompt:    "do the thing",
		RunID:     "run-1",
		StepID:    "step-1",
		AttemptID: "attempt-1",
	})
	if err != nil {
		t.Fatalf("Run() error = %v, want nil", err)
	}

	got, err := os.ReadFile(argvOut) //nolint:gosec // test-only: argvOut is a path this test built itself under t.TempDir()
	if err != nil {
		t.Fatalf("reading argv-out: %v", err)
	}
	wantSettingsPath := filepath.Join(settingsRoot, "run-1", "settings.json")
	wantArgv := []string{"-p", "--output-format", "stream-json", "--verbose", "--settings", wantSettingsPath}
	if string(got) != strings.Join(wantArgv, "\n") {
		t.Errorf("argv = %q, want %q", strings.Split(string(got), "\n"), wantArgv)
	}

	if _, err := os.Stat(wantSettingsPath); err != nil {
		t.Errorf("settings file not written at %s: %v", wantSettingsPath, err)
	}
}

// TestRun_SettingsFileOutsideWorktree asserts AC5's "outside the
// worktree" requirement directly: the written settings path never
// shares a path-prefix with input.WorkDir.
func TestRun_SettingsFileOutsideWorktree(t *testing.T) {
	scriptPath := writeScript(t, fakeScript{Lines: []string{`{"type":"system"}`}})
	settingsRoot := t.TempDir()

	blobs := newFakeBlobStore()
	executor := host.New(blobs,
		host.WithClaudePath(fakeClaudeBin),
		host.WithSettingsRoot(settingsRoot),
		host.WithEnv(baseEnv("FAKECLAUDE_SCRIPT="+scriptPath)),
	)

	workDir := t.TempDir()
	_, err := executor.Run(context.Background(), core.StepInput{
		WorkDir:   workDir,
		Prompt:    "do the thing",
		RunID:     "run-2",
		StepID:    "step-1",
		AttemptID: "attempt-1",
	})
	if err != nil {
		t.Fatalf("Run() error = %v, want nil", err)
	}

	settingsPath := filepath.Join(settingsRoot, "run-2", "settings.json")
	resolvedWorkDir, err := filepath.EvalSymlinks(workDir)
	if err != nil {
		t.Fatalf("resolving workDir: %v", err)
	}
	if strings.HasPrefix(settingsPath, resolvedWorkDir) {
		t.Errorf("settings path %q shares a prefix with workDir %q, want it outside the worktree", settingsPath, resolvedWorkDir)
	}
}

// TestRun_SettingsFileAllowsOnlyWorktree parses the written settings
// JSON and asserts its permission rules allow Edit only under workDir
// and deny it everywhere else, per the "Orchestrator correction" in
// design.md: allow entries are Edit(//<worktree>/**), deny entries
// never match the worktree, no entry uses Write(, and no deny entry is
// the broad Edit(**).
func TestRun_SettingsFileAllowsOnlyWorktree(t *testing.T) {
	scriptPath := writeScript(t, fakeScript{Lines: []string{`{"type":"system"}`}})
	settingsRoot := t.TempDir()

	blobs := newFakeBlobStore()
	executor := host.New(blobs,
		host.WithClaudePath(fakeClaudeBin),
		host.WithSettingsRoot(settingsRoot),
		host.WithEnv(baseEnv("FAKECLAUDE_SCRIPT="+scriptPath)),
	)

	workDir := t.TempDir()
	resolvedWorkDir, err := filepath.EvalSymlinks(workDir)
	if err != nil {
		t.Fatalf("resolving workDir: %v", err)
	}
	_, err = executor.Run(context.Background(), core.StepInput{
		WorkDir:   workDir,
		Prompt:    "do the thing",
		RunID:     "run-3",
		StepID:    "step-1",
		AttemptID: "attempt-1",
	})
	if err != nil {
		t.Fatalf("Run() error = %v, want nil", err)
	}

	settingsPath := filepath.Join(settingsRoot, "run-3", "settings.json")
	data, err := os.ReadFile(settingsPath) //nolint:gosec // test-only: settingsPath is built from t.TempDir() values
	if err != nil {
		t.Fatalf("reading settings file: %v", err)
	}

	var settings struct {
		Permissions struct {
			Deny  []string `json:"deny"`
			Allow []string `json:"allow"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal(data, &settings); err != nil {
		t.Fatalf("Unmarshal settings file: %v\ncontent: %s", err, data)
	}

	if len(settings.Permissions.Allow) == 0 {
		t.Fatal("permissions.allow is empty, want at least one entry scoped to the worktree")
	}
	worktreeNoSlash := strings.TrimPrefix(resolvedWorkDir, "/")
	wantAllow := "Edit(//" + worktreeNoSlash + "/**)"
	for _, a := range settings.Permissions.Allow {
		if a != wantAllow {
			t.Errorf("allow entry = %q, want %q", a, wantAllow)
		}
		if strings.HasPrefix(a, "Write(") {
			t.Errorf("allow entry %q uses Write(, want Edit( only (Write never matches anything)", a)
		}
	}

	if len(settings.Permissions.Deny) == 0 {
		t.Fatal("permissions.deny is empty, want at least one entry")
	}
	for _, d := range settings.Permissions.Deny {
		if d == "Edit(**)" {
			t.Errorf("deny entry is the broad %q, want no broad Edit(**) deny (it would also block the worktree)", d)
		}
		if strings.Contains(d, worktreeNoSlash) {
			t.Errorf("deny entry %q matches the worktree, want every deny entry to avoid it", d)
		}
		if strings.HasPrefix(d, "Write(") {
			t.Errorf("deny entry %q uses Write(, want Edit( only (Write never matches anything)", d)
		}
	}
}

// TestRun_RejectsRunIDPathTraversal covers the review fix: a RunID
// that could escape the settings root (a ".." component, a path
// separator, or an absolute-looking value) is rejected before any
// filesystem write, and the CLI itself is never started.
func TestRun_RejectsRunIDPathTraversal(t *testing.T) {
	badRunIDs := []string{"../worktrees/wt", "..", ".", "", "/etc/passwd", "a/b"}

	for _, runID := range badRunIDs {
		t.Run(runID, func(t *testing.T) {
			scriptPath := writeScript(t, fakeScript{Lines: []string{`{"type":"system"}`}})
			argvOut := filepath.Join(t.TempDir(), "argv.txt")
			settingsRoot := t.TempDir()

			blobs := newFakeBlobStore()
			executor := host.New(blobs,
				host.WithClaudePath(fakeClaudeBin),
				host.WithSettingsRoot(settingsRoot),
				host.WithEnv(baseEnv(
					"FAKECLAUDE_SCRIPT="+scriptPath,
					"FAKECLAUDE_ARGV_OUT="+argvOut,
				)),
			)

			workDir := t.TempDir()
			_, err := executor.Run(context.Background(), core.StepInput{
				WorkDir:   workDir,
				Prompt:    "do the thing",
				RunID:     runID,
				StepID:    "step-1",
				AttemptID: "attempt-1",
			})
			if err == nil {
				t.Fatalf("Run() error = nil, want non-nil for RunID %q", runID)
			}
			if _, statErr := os.Stat(argvOut); !os.IsNotExist(statErr) {
				t.Errorf("fakeclaude ran (argv-out file exists) despite the invalid RunID %q", runID)
			}
		})
	}
}

func TestRun_TranscriptSurvivesKill(t *testing.T) {
	lines := []string{
		`{"type":"system","n":1}`,
		`{"type":"system","n":2}`,
		`{"type":"system","n":3}`,
		`{"type":"system","n":4}`,
		`{"type":"system","n":5}`,
	}
	scriptPath := writeScript(t, fakeScript{Lines: lines})

	blobs := newFakeBlobStore()
	executor := host.New(blobs,
		host.WithClaudePath(fakeClaudeBin),
		host.WithGrace(50*time.Millisecond),
		host.WithEnv(baseEnv(
			"FAKECLAUDE_SCRIPT="+scriptPath,
			"FAKECLAUDE_EMIT_DELAY=60ms",
		)),
	)

	const key = "runs/run-2/steps/step-2/attempts/attempt-2/transcript.jsonl"

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	var result core.StepResult
	var runErr error
	go func() {
		defer close(done)
		result, runErr = executor.Run(ctx, core.StepInput{
			WorkDir:   t.TempDir(),
			Prompt:    "go",
			RunID:     "run-2",
			StepID:    "step-2",
			AttemptID: "attempt-2",
		})
	}()

	deadline := time.Now().Add(5 * time.Second)
	for {
		if b, ok := blobs.get(key); ok && bytes.Count(b, []byte("\n")) >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for at least 2 persisted transcript lines")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after cancel")
	}

	if !errors.Is(runErr, context.Canceled) {
		t.Errorf("Run() error = %v, want wrapping context.Canceled", runErr)
	}
	if result.Status != core.StepCancelled {
		t.Errorf("Status = %q, want %q", result.Status, core.StepCancelled)
	}

	b, ok := blobs.get(key)
	if !ok {
		t.Fatal("transcript blob was never written")
	}
	got := string(b)
	if !strings.HasSuffix(got, "\n") {
		t.Fatalf("transcript blob does not end with a complete line: %q", got)
	}
	gotLines := strings.Split(strings.TrimRight(got, "\n"), "\n")
	if len(gotLines) < 2 {
		t.Fatalf("transcript has %d lines, want at least 2", len(gotLines))
	}
	if len(gotLines) >= len(lines) {
		t.Fatalf("transcript has all %d lines; test did not actually kill mid-stream", len(gotLines))
	}
	for i, l := range gotLines {
		if l != lines[i] {
			t.Errorf("transcript line %d = %q, want %q", i, l, lines[i])
		}
	}
}

// resultLine returns a JSON-encoded stream-json "result" line matching
// the fake CLI's own result event shape.
func resultLine(t *testing.T, fields map[string]any) string {
	t.Helper()
	merged := map[string]any{"type": "result"}
	for k, v := range fields {
		merged[k] = v
	}
	b, err := json.Marshal(merged)
	if err != nil {
		t.Fatalf("marshal result line: %v", err)
	}
	return string(b)
}

// assistantLine returns a JSON-encoded stream-json "assistant" line
// carrying a nested message.usage object, mirroring Claude's own
// per-turn usage event shape.
func assistantLine(t *testing.T, usage map[string]any) string {
	t.Helper()
	merged := map[string]any{
		"type":    "assistant",
		"message": map[string]any{"usage": usage},
	}
	b, err := json.Marshal(merged)
	if err != nil {
		t.Fatalf("marshal assistant line: %v", err)
	}
	return string(b)
}

func TestRun_ParsesResultEvent(t *testing.T) {
	cost := 0.05
	lines := []string{
		`{"type":"system","subtype":"init"}`,
		`{"type":"assistant","text":"working"}`,
		resultLine(t, map[string]any{
			"subtype":        "success",
			"is_error":       false,
			"result":         "done",
			"session_id":     "sess-1",
			"total_cost_usd": cost,
			"usage":          map[string]any{"input_tokens": 10, "output_tokens": 20},
		}),
	}
	scriptPath := writeScript(t, fakeScript{Lines: lines})

	blobs := newFakeBlobStore()
	executor := host.New(blobs,
		host.WithClaudePath(fakeClaudeBin),
		host.WithEnv(baseEnv("FAKECLAUDE_SCRIPT="+scriptPath)),
	)

	result, err := executor.Run(context.Background(), core.StepInput{
		WorkDir:   t.TempDir(),
		Prompt:    "go",
		RunID:     "run-3",
		StepID:    "step-3",
		AttemptID: "attempt-3",
	})
	if err != nil {
		t.Fatalf("Run() error = %v, want nil", err)
	}

	if result.Status != core.StepSucceeded {
		t.Errorf("Status = %q, want %q", result.Status, core.StepSucceeded)
	}
	if result.FinalText != "done" {
		t.Errorf("FinalText = %q, want %q", result.FinalText, "done")
	}
	if result.SessionID != "sess-1" {
		t.Errorf("SessionID = %q, want %q", result.SessionID, "sess-1")
	}
	if result.InputTokens != 10 {
		t.Errorf("InputTokens = %d, want 10", result.InputTokens)
	}
	if result.OutputTokens != 20 {
		t.Errorf("OutputTokens = %d, want 20", result.OutputTokens)
	}
	if result.CostUSD != cost {
		t.Errorf("CostUSD = %v, want %v", result.CostUSD, cost)
	}
}

// TestRun_ParsesCachedTokens covers the result event's cache-creation and
// cache-read token fields, which StepResult.CachedTokens sums (AC2).
func TestRun_ParsesCachedTokens(t *testing.T) {
	lines := []string{
		resultLine(t, map[string]any{
			"is_error":   false,
			"result":     "done",
			"session_id": "sess-cached",
			"usage": map[string]any{
				"input_tokens":                10,
				"output_tokens":               20,
				"cache_creation_input_tokens": 7,
				"cache_read_input_tokens":     3,
			},
		}),
	}
	scriptPath := writeScript(t, fakeScript{Lines: lines})

	blobs := newFakeBlobStore()
	executor := host.New(blobs,
		host.WithClaudePath(fakeClaudeBin),
		host.WithEnv(baseEnv("FAKECLAUDE_SCRIPT="+scriptPath)),
	)

	result, err := executor.Run(context.Background(), core.StepInput{
		WorkDir:   t.TempDir(),
		Prompt:    "go",
		RunID:     "run-cached",
		StepID:    "step-cached",
		AttemptID: "attempt-cached",
	})
	if err != nil {
		t.Fatalf("Run() error = %v, want nil", err)
	}
	if result.CachedTokens != 10 {
		t.Errorf("CachedTokens = %d, want 10 (7 creation + 3 read)", result.CachedTokens)
	}
	if result.InputTokens != 10 {
		t.Errorf("InputTokens = %d, want 10, unaffected by the cache fields", result.InputTokens)
	}
	if result.OutputTokens != 20 {
		t.Errorf("OutputTokens = %d, want 20, unaffected by the cache fields", result.OutputTokens)
	}
}

func TestRun_RecordsCLIVersion(t *testing.T) {
	scriptPath := writeScript(t, fakeScript{Lines: []string{
		resultLine(t, map[string]any{"is_error": false, "result": "ok", "session_id": "sess-2"}),
	}})

	blobs := newFakeBlobStore()
	executor := host.New(blobs,
		host.WithClaudePath(fakeClaudeBin),
		host.WithEnv(baseEnv(
			"FAKECLAUDE_SCRIPT="+scriptPath,
			"FAKECLAUDE_VERSION_STRING=9.9.9 (fakeclaude)",
		)),
	)

	result, err := executor.Run(context.Background(), core.StepInput{
		WorkDir:   t.TempDir(),
		Prompt:    "go",
		RunID:     "run-4",
		StepID:    "step-4",
		AttemptID: "attempt-4",
	})
	if err != nil {
		t.Fatalf("Run() error = %v, want nil", err)
	}
	if result.CLIVersion != "9.9.9 (fakeclaude)" {
		t.Errorf("StepResult.CLIVersion = %q, want %q", result.CLIVersion, "9.9.9 (fakeclaude)")
	}

	b, ok := blobs.get("runs/run-4/steps/step-4/attempts/attempt-4/metadata.json")
	if !ok {
		t.Fatal("metadata blob was never written")
	}
	var meta struct {
		CLIVersion string `json:"cli_version"`
	}
	if err := json.Unmarshal(b, &meta); err != nil {
		t.Fatalf("unmarshal metadata blob: %v", err)
	}
	if meta.CLIVersion != "9.9.9 (fakeclaude)" {
		t.Errorf("metadata cli_version = %q, want %q", meta.CLIVersion, "9.9.9 (fakeclaude)")
	}
}

func TestRun_NoResultEvent_UsesExitCode(t *testing.T) {
	stderrLines := make([]string, 0, 60)
	for i := 0; i < 60; i++ {
		stderrLines = append(stderrLines, fmt.Sprintf("stderr line %d", i))
	}
	scriptPath := writeScript(t, fakeScript{
		Lines:  []string{`{"type":"system","subtype":"init"}`},
		Stderr: stderrLines,
	})

	blobs := newFakeBlobStore()
	executor := host.New(blobs,
		host.WithClaudePath(fakeClaudeBin),
		host.WithEnv(baseEnv(
			"FAKECLAUDE_SCRIPT="+scriptPath,
			"FAKECLAUDE_EXIT=3",
		)),
	)

	result, err := executor.Run(context.Background(), core.StepInput{
		WorkDir:   t.TempDir(),
		Prompt:    "go",
		RunID:     "run-5",
		StepID:    "step-5",
		AttemptID: "attempt-5",
	})
	if err != nil {
		t.Fatalf("Run() error = %v, want nil (normal exit returns nil error per core.Executor)", err)
	}
	if result.Status != core.StepFailed {
		t.Errorf("Status = %q, want %q", result.Status, core.StepFailed)
	}
	if result.ExitCode != 3 {
		t.Errorf("ExitCode = %d, want 3", result.ExitCode)
	}

	b, ok := blobs.get("runs/run-5/steps/step-5/attempts/attempt-5/stderr-tail.txt")
	if !ok {
		t.Fatal("stderr-tail blob was never written")
	}
	got := strings.Split(string(b), "\n")
	if len(got) != 50 {
		t.Fatalf("stderr-tail has %d lines, want 50", len(got))
	}
	wantTail := stderrLines[len(stderrLines)-50:]
	for i, line := range got {
		if line != wantTail[i] {
			t.Errorf("stderr-tail line %d = %q, want %q", i, line, wantTail[i])
		}
	}
}

func TestRun_NonJSONLineTolerated(t *testing.T) {
	lines := []string{
		`{"type":"system","subtype":"init"}`,
		"this is not json",
		resultLine(t, map[string]any{"is_error": false, "result": "done", "session_id": "sess-6"}),
	}
	scriptPath := writeScript(t, fakeScript{Lines: lines})

	blobs := newFakeBlobStore()
	executor := host.New(blobs,
		host.WithClaudePath(fakeClaudeBin),
		host.WithEnv(baseEnv("FAKECLAUDE_SCRIPT="+scriptPath)),
	)

	result, err := executor.Run(context.Background(), core.StepInput{
		WorkDir:   t.TempDir(),
		Prompt:    "go",
		RunID:     "run-6",
		StepID:    "step-6",
		AttemptID: "attempt-6",
	})
	if err != nil {
		t.Fatalf("Run() error = %v, want nil", err)
	}
	if result.Status != core.StepSucceeded {
		t.Errorf("Status = %q, want %q (a non-JSON line must not by itself fail the step)", result.Status, core.StepSucceeded)
	}

	b, ok := blobs.get("runs/run-6/steps/step-6/attempts/attempt-6/transcript.jsonl")
	if !ok {
		t.Fatal("transcript blob was never written")
	}
	got := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if len(got) != len(lines) {
		t.Fatalf("transcript has %d lines, want %d", len(got), len(lines))
	}
	if got[1] != "this is not json" {
		t.Errorf("transcript line 1 = %q, want %q", got[1], "this is not json")
	}
}

func TestRun_Timeout(t *testing.T) {
	scriptPath := writeScript(t, fakeScript{})

	blobs := newFakeBlobStore()
	executor := host.New(blobs,
		host.WithClaudePath(fakeClaudeBin),
		host.WithTimeout(30*time.Millisecond),
		host.WithGrace(50*time.Millisecond),
		host.WithEnv(baseEnv(
			"FAKECLAUDE_SCRIPT="+scriptPath,
			"FAKECLAUDE_SLEEP=2s",
		)),
	)

	start := time.Now()
	result, err := executor.Run(context.Background(), core.StepInput{
		WorkDir:   t.TempDir(),
		Prompt:    "go",
		RunID:     "run-7",
		StepID:    "step-7",
		AttemptID: "attempt-7",
	})
	elapsed := time.Since(start)

	if err != nil {
		t.Errorf("Run() error = %v, want nil (a step-owned timeout returns a nil error)", err)
	}
	if result.Status != core.StepTimeout {
		t.Errorf("Status = %q, want %q", result.Status, core.StepTimeout)
	}
	if elapsed > 2*time.Second {
		t.Errorf("Run() took %s, want well under the fake's 2s sleep (timeout should have stopped it early)", elapsed)
	}
}

func TestRun_CancelKillsWholeTree(t *testing.T) {
	scriptPath := writeScript(t, fakeScript{})
	const grace = 100 * time.Millisecond

	blobs := newFakeBlobStore()
	executor := host.New(blobs,
		host.WithClaudePath(fakeClaudeBin),
		host.WithGrace(grace),
		host.WithEnv(baseEnv(
			"FAKECLAUDE_SCRIPT="+scriptPath,
			"FAKECLAUDE_SLEEP=5s",
			"FAKECLAUDE_SPAWN_CHILD=1",
			"FAKECLAUDE_IGNORE_TERM=1",
		)),
	)

	const key = "runs/run-8/steps/step-8/attempts/attempt-8/transcript.jsonl"
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	var result core.StepResult
	var runErr error
	go func() {
		defer close(done)
		result, runErr = executor.Run(ctx, core.StepInput{
			WorkDir:   t.TempDir(),
			Prompt:    "go",
			RunID:     "run-8",
			StepID:    "step-8",
			AttemptID: "attempt-8",
		})
	}()

	var childPID int
	deadline := time.Now().Add(5 * time.Second)
	for childPID == 0 {
		if b, ok := blobs.get(key); ok {
			for _, line := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
				var spawned struct {
					Type string `json:"type"`
					PID  int    `json:"pid"`
				}
				if json.Unmarshal([]byte(line), &spawned) == nil && spawned.Type == "spawned_child" {
					childPID = spawned.PID
				}
			}
		}
		if childPID != 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for the spawned-child transcript line")
		}
		time.Sleep(5 * time.Millisecond)
	}

	cancelTime := time.Now()
	cancel()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
	elapsed := time.Since(cancelTime)

	if !errors.Is(runErr, context.Canceled) {
		t.Errorf("Run() error = %v, want wrapping context.Canceled", runErr)
	}
	if result.Status != core.StepCancelled {
		t.Errorf("Status = %q, want %q", result.Status, core.StepCancelled)
	}
	if elapsed > grace+2*time.Second {
		t.Errorf("Run() took %s after cancel, want under grace(%s)+2s", elapsed, grace)
	}

	// Run already guarantees the spawned child is no longer alive by the
	// time it returns (that is exactly what the elapsed-time assertion
	// above checks, via Stop's own zombie-aware definition of an empty
	// group): check that with procs.IsAlive, which draws the same
	// distinction, rather than a bare kill(pid, 0) probe, which cannot
	// tell an unreaped zombie from a still-running process and would
	// depend on however long it takes whichever process ends up
	// adopting the zombie to reap it.
	if procs.IsAlive(childPID) {
		t.Errorf("spawned child pid %d is still alive after cancel", childPID)
	}
}

// pidAlive reports whether pid answers a liveness probe (signal 0). It
// does not distinguish a zombie from a genuinely running process; most
// callers that care about that distinction should use procs.IsAlive
// instead.
func pidAlive(pid int) bool {
	if pid == 0 {
		return false
	}
	return syscall.Kill(pid, 0) == nil
}

func TestRun_ClaudeNotOnPath(t *testing.T) {
	blobs := newFakeBlobStore()
	executor := host.New(blobs, host.WithEnv([]string{"PATH=" + t.TempDir()}))

	_, err := executor.Run(context.Background(), core.StepInput{
		WorkDir:   t.TempDir(),
		Prompt:    "go",
		RunID:     "run-9",
		StepID:    "step-9",
		AttemptID: "attempt-9",
	})
	if !errors.Is(err, host.ErrClaudeNotFound) {
		t.Fatalf("Run() error = %v, want wrapping host.ErrClaudeNotFound", err)
	}
	if !strings.Contains(err.Error(), "onrise doctor") {
		t.Errorf("Run() error = %q, want it to mention `onrise doctor`", err.Error())
	}
}

func TestRun_NeverOpensClaudeConfig(t *testing.T) {
	home := t.TempDir()
	for _, sub := range []string{".claude", ".config"} {
		dir := filepath.Join(home, sub)
		if err := os.Mkdir(dir, 0o000); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) }) //nolint:gosec // 0700 restores traversal on this test-only directory so t.TempDir() can clean it up; it is not written as data
	}

	scriptPath := writeScript(t, fakeScript{Lines: []string{
		resultLine(t, map[string]any{"is_error": false, "result": "ok", "session_id": "sess-10"}),
	}})

	blobs := newFakeBlobStore()
	executor := host.New(blobs,
		host.WithClaudePath(fakeClaudeBin),
		host.WithEnv(baseEnv(
			"FAKECLAUDE_SCRIPT="+scriptPath,
			"HOME="+home,
		)),
	)

	result, err := executor.Run(context.Background(), core.StepInput{
		WorkDir:   t.TempDir(),
		Prompt:    "go",
		RunID:     "run-10",
		StepID:    "step-10",
		AttemptID: "attempt-10",
	})
	if err != nil {
		t.Fatalf("Run() error = %v, want nil (host itself must never open HOME/.claude or HOME/.config)", err)
	}
	if result.Status != core.StepSucceeded {
		t.Errorf("Status = %q, want %q", result.Status, core.StepSucceeded)
	}
}

func TestRun_StripsGitHubTokenEnv(t *testing.T) {
	scriptPath := writeScript(t, fakeScript{})

	blobs := newFakeBlobStore()
	executor := host.New(blobs,
		host.WithClaudePath(fakeClaudeBin),
		host.WithEnv(baseEnv(
			"FAKECLAUDE_SCRIPT="+scriptPath,
			"FAKECLAUDE_DUMP_ENV=1",
			"GITHUB_TOKEN=secret1",
			"GH_TOKEN=secret2",
			"ORDINARY_VAR=survives",
		)),
	)

	result, err := executor.Run(context.Background(), core.StepInput{
		WorkDir:   t.TempDir(),
		Prompt:    "go",
		RunID:     "run-11",
		StepID:    "step-11",
		AttemptID: "attempt-11",
	})
	if err != nil {
		t.Fatalf("Run() error = %v, want nil", err)
	}
	if result.Status != core.StepSucceeded {
		t.Errorf("Status = %q, want %q", result.Status, core.StepSucceeded)
	}

	b, ok := blobs.get("runs/run-11/steps/step-11/attempts/attempt-11/transcript.jsonl")
	if !ok {
		t.Fatal("transcript blob was never written")
	}
	got := string(b)
	if strings.Contains(got, "GITHUB_TOKEN=secret1") {
		t.Error("transcript contains GITHUB_TOKEN=secret1, want it stripped from the child's environment")
	}
	if strings.Contains(got, "GH_TOKEN=secret2") {
		t.Error("transcript contains GH_TOKEN=secret2, want it stripped from the child's environment")
	}
	if !strings.Contains(got, "ORDINARY_VAR=survives") {
		t.Error("transcript does not contain ORDINARY_VAR=survives: the filter must remove only GITHUB_TOKEN/GH_TOKEN, not the whole environment")
	}
}

// TestRun_CancelNeverLosesOutputEmittedBeforeDeath repeatedly cancels a
// run whose fake CLI writes a few "setup" lines immediately, then catches
// SIGTERM and writes one final line before exiting. A slowBlobStore
// keeps the reading goroutine busy inside Put for each setup line, so
// cancelling moments after start reliably lands while the reader is
// still working through the setup lines -- long before it would get back
// to reading the final line sitting in the pipe. This surfaces a race
// between (*procs.Handle).Stop's internal Wait call -- which, per
// exec.Cmd.Wait's own documented contract, closes any pipe cmd created as
// soon as it sees the process exit -- and the still-draining reader: if
// Stop's Wait runs first, it closes the pipe out from under the reader
// and the final line is lost.
func TestRun_CancelNeverLosesOutputEmittedBeforeDeath(t *testing.T) {
	const iterations = 5
	for i := 0; i < iterations; i++ {
		setup := []string{"setup-0", "setup-1", "setup-2", "setup-3", "setup-4"}
		scriptPath := writeScript(t, fakeScript{Lines: setup})
		finalLine := fmt.Sprintf("final-line-before-exit-%d", i)

		inner := newFakeBlobStore()
		transcriptWritten := make(chan struct{}, 1)
		executor := host.New(&slowBlobStore{BlobStore: inner, delay: 30 * time.Millisecond, transcriptWritten: transcriptWritten},
			host.WithClaudePath(fakeClaudeBin),
			host.WithGrace(200*time.Millisecond),
			host.WithEnv(baseEnv(
				"FAKECLAUDE_SCRIPT="+scriptPath,
				"FAKECLAUDE_SLEEP=5s",
				"FAKECLAUDE_WRITE_ON_TERM="+finalLine,
			)),
		)

		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		var result core.StepResult
		var runErr error
		go func() {
			defer close(done)
			result, runErr = executor.Run(ctx, core.StepInput{
				WorkDir:   t.TempDir(),
				Prompt:    "go",
				RunID:     fmt.Sprintf("run-13-%d", i),
				StepID:    "step-13",
				AttemptID: "attempt-13",
			})
		}()

		// The version check and metadata Put precede process startup and
		// can exceed a fixed sleep on a loaded runner. Wait until the first
		// setup line is persisted, while the remaining lines still occupy
		// the pipe and the reader is slowed by later Put calls.
		select {
		case <-transcriptWritten:
		case <-time.After(5 * time.Second):
			t.Fatalf("iteration %d: first setup line was not persisted", i)
		}
		cancel()

		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("iteration %d: Run did not return after cancel", i)
		}

		if !errors.Is(runErr, context.Canceled) {
			t.Fatalf("iteration %d: Run() error = %v, want wrapping context.Canceled", i, runErr)
		}
		if result.Status != core.StepCancelled {
			t.Fatalf("iteration %d: Status = %q, want %q", i, result.Status, core.StepCancelled)
		}

		key := fmt.Sprintf("runs/run-13-%d/steps/step-13/attempts/attempt-13/transcript.jsonl", i)
		b, ok := inner.get(key)
		if !ok {
			t.Fatalf("iteration %d: transcript blob was never written", i)
		}
		got := string(b)
		for _, line := range setup {
			if !strings.Contains(got, line) {
				t.Fatalf("iteration %d: transcript missing setup line %q: %q", i, line, got)
			}
		}
		if !strings.Contains(got, finalLine) {
			t.Fatalf("iteration %d: transcript does not contain %q, output emitted right before the process died was lost: %q", i, finalLine, got)
		}
	}
}

// TestRun_TruncatedFinalLineNotPersistedAsComplete writes a complete
// result line, then a final fragment with no trailing newline (as a
// killed or otherwise-interrupted process would leave behind). AC2
// requires the transcript blob to hold every complete line received;
// an incomplete final fragment must never be persisted as if it were
// one.
func TestRun_TruncatedFinalLineNotPersistedAsComplete(t *testing.T) {
	resultLine := resultLine(t, map[string]any{
		"type": "result", "subtype": "success", "is_error": false,
		"result": "ok", "session_id": "sess-14",
	})
	partial := "this fragment has no trailing newline and must be dropped"
	scriptPath := writeScript(t, fakeScript{Lines: []string{resultLine}})

	blobs := newFakeBlobStore()
	executor := host.New(blobs,
		host.WithClaudePath(fakeClaudeBin),
		host.WithEnv(baseEnv(
			"FAKECLAUDE_SCRIPT="+scriptPath,
			"FAKECLAUDE_TRAILING_PARTIAL="+partial,
		)),
	)

	result, err := executor.Run(context.Background(), core.StepInput{
		WorkDir: t.TempDir(), Prompt: "go",
		RunID: "run-15", StepID: "step-15", AttemptID: "attempt-15",
	})
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if result.Status != core.StepSucceeded {
		t.Fatalf("Status = %q, want %q", result.Status, core.StepSucceeded)
	}

	b, ok := blobs.get("runs/run-15/steps/step-15/attempts/attempt-15/transcript.jsonl")
	if !ok {
		t.Fatal("transcript blob was never written")
	}
	got := string(b)
	if strings.Contains(got, partial) {
		t.Fatalf("transcript contains the truncated final fragment, want it dropped: %q", got)
	}
	want := resultLine + "\n"
	if got != want {
		t.Fatalf("transcript = %q, want %q", got, want)
	}
}

// ctxHonoringBlobStore wraps a fakeBlobStore and fails Put with ctx's
// own error whenever ctx is already done, the way a real store backed
// by a context-aware driver would.
type ctxHonoringBlobStore struct {
	*fakeBlobStore
}

func (s *ctxHonoringBlobStore) Put(ctx context.Context, key string, data io.Reader) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.fakeBlobStore.Put(ctx, key, data)
}

// TestRun_CancelDuringStartupReturnsStepCancelled cancels ctx before
// Run is even called. core.Executor's contract is that any
// ctx-attributable stop, at any point, returns StepCancelled with an
// error wrapping ctx.Err(); the metadata Put during startup must honor
// that even though it never reaches the point of starting claude.
func TestRun_CancelDuringStartupReturnsStepCancelled(t *testing.T) {
	blobs := &ctxHonoringBlobStore{fakeBlobStore: newFakeBlobStore()}
	executor := host.New(blobs,
		host.WithClaudePath(fakeClaudeBin),
		host.WithEnv(baseEnv("FAKECLAUDE_SCRIPT="+writeScript(t, fakeScript{}))),
	)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	result, err := executor.Run(ctx, core.StepInput{
		WorkDir: t.TempDir(), Prompt: "go",
		RunID: "run-16", StepID: "step-16", AttemptID: "attempt-16",
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run() error = %v, want wrapping context.Canceled", err)
	}
	if result.Status != core.StepCancelled {
		t.Fatalf("Status = %q, want %q", result.Status, core.StepCancelled)
	}
}

// TestRun_ErrorSubtypeWithoutIsErrorFlagged covers a result event whose
// subtype starts with "error" (Claude Code's convention for an abnormal
// stop, e.g. "error_max_turns") but whose is_error field is absent (so
// it decodes as its zero value, false). Status must still be StepFailed:
// is_error alone is not a reliable signal of failure.
func TestRun_ErrorSubtypeWithoutIsErrorFlagged(t *testing.T) {
	lines := []string{
		resultLine(t, map[string]any{
			"subtype":    "error_max_turns",
			"result":     "ran out of turns",
			"session_id": "sess-17",
		}),
	}
	scriptPath := writeScript(t, fakeScript{Lines: lines})

	blobs := newFakeBlobStore()
	executor := host.New(blobs,
		host.WithClaudePath(fakeClaudeBin),
		host.WithEnv(baseEnv("FAKECLAUDE_SCRIPT="+scriptPath)),
	)

	result, err := executor.Run(context.Background(), core.StepInput{
		WorkDir: t.TempDir(), Prompt: "go",
		RunID: "run-18", StepID: "step-18", AttemptID: "attempt-18",
	})
	if err != nil {
		t.Fatalf("Run() error = %v, want nil", err)
	}
	if result.Status != core.StepFailed {
		t.Errorf("Status = %q, want %q", result.Status, core.StepFailed)
	}
}

// TestRun_OversizedLineFailsExplicitly uses a small configured
// transcript.MaxLineSize and a single stdout line one byte over it.
// transcript.Reader discards an oversized line's bytes entirely (by
// design, to bound memory), so there is no line left to persist;
// AC2 is instead satisfied by failing the run explicitly, loudly,
// rather than silently continuing past lost data (which could include
// the final result event).
func TestRun_OversizedLineFailsExplicitly(t *testing.T) {
	const maxLineSize = 64
	oversized := strings.Repeat("x", maxLineSize+1)
	scriptPath := writeScript(t, fakeScript{Lines: []string{oversized}})

	blobs := newFakeBlobStore()
	executor := host.New(blobs,
		host.WithClaudePath(fakeClaudeBin),
		host.WithMaxLineSize(maxLineSize),
		host.WithEnv(baseEnv("FAKECLAUDE_SCRIPT="+scriptPath)),
	)

	_, err := executor.Run(context.Background(), core.StepInput{
		WorkDir: t.TempDir(), Prompt: "go",
		RunID: "run-19", StepID: "step-19", AttemptID: "attempt-19",
	})
	if err == nil {
		t.Fatal("Run() error = nil, want an error reporting the oversized line")
	}
	if !strings.Contains(err.Error(), "exceeds") {
		t.Errorf("Run() error = %v, want it to mention the line exceeding the limit", err)
	}
}

// TestRun_StderrTailSurvivesOversizedLine writes one stderr line well
// over the old bufio.Scanner cap (16 MiB), followed by 60 short lines.
// bufio.Scanner.Scan returns false and stops entirely the first time a
// token exceeds its configured buffer, losing every line after it;
// AC5 needs the actual last 50 lines regardless of any one line's
// size.
func TestRun_StderrTailSurvivesOversizedLine(t *testing.T) {
	huge := strings.Repeat("x", 16*1024*1024+100)
	stderrLines := []string{huge}
	var wantShort []string
	for i := 0; i < 60; i++ {
		line := fmt.Sprintf("stderr-short-line-%d", i)
		stderrLines = append(stderrLines, line)
		wantShort = append(wantShort, line)
	}
	// No result event, so Run writes the stderr tail blob (AC5).
	scriptPath := writeScript(t, fakeScript{Lines: []string{`{"type":"system"}`}, Stderr: stderrLines})

	blobs := newFakeBlobStore()
	executor := host.New(blobs,
		host.WithClaudePath(fakeClaudeBin),
		host.WithEnv(baseEnv("FAKECLAUDE_SCRIPT="+scriptPath, "FAKECLAUDE_EXIT=1")),
	)

	result, err := executor.Run(context.Background(), core.StepInput{
		WorkDir: t.TempDir(), Prompt: "go",
		RunID: "run-20", StepID: "step-20", AttemptID: "attempt-20",
	})
	if err != nil {
		t.Fatalf("Run() error = %v, want nil", err)
	}
	if result.Status != core.StepFailed {
		t.Fatalf("Status = %q, want %q", result.Status, core.StepFailed)
	}

	b, ok := blobs.get("runs/run-20/steps/step-20/attempts/attempt-20/stderr-tail.txt")
	if !ok {
		t.Fatal("stderr-tail blob was never written")
	}
	got := strings.Split(string(b), "\n")
	want := wantShort[len(wantShort)-50:]
	if len(got) != len(want) {
		t.Fatalf("got %d lines, want %d: %v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("line %d = %q, want %q", i, got[i], want[i])
		}
	}
}

// TestRun_GrandchildHoldingPipeDoesNotBlockRun spawns a background
// grandchild that inherits stdout/stderr directly (so it holds the
// pipe's write end open) and exits the direct process immediately
// after. The direct process exiting closes only its own copy of the
// pipe; without stopping the rest of the process group, the read side
// never sees EOF and Run can hang or exceed its timeout waiting to
// drain. Run must return promptly, well under the step timeout, with
// the lines the direct process emitted before it exited, and leave no
// surviving process.
func TestRun_GrandchildHoldingPipeDoesNotBlockRun(t *testing.T) {
	lines := []string{`{"type":"system","subtype":"init"}`}
	scriptPath := writeScript(t, fakeScript{Lines: lines})

	blobs := newFakeBlobStore()
	executor := host.New(blobs,
		host.WithClaudePath(fakeClaudeBin),
		host.WithTimeout(5*time.Second),
		host.WithGrace(50*time.Millisecond),
		host.WithDrainGrace(50*time.Millisecond),
		host.WithEnv(baseEnv(
			"FAKECLAUDE_SCRIPT="+scriptPath,
			"FAKECLAUDE_SPAWN_DETACHED_CHILD=1",
		)),
	)

	done := make(chan struct{})
	var result core.StepResult
	var runErr error
	start := time.Now()
	go func() {
		defer close(done)
		result, runErr = executor.Run(context.Background(), core.StepInput{
			WorkDir: t.TempDir(), Prompt: "go",
			RunID: "run-21", StepID: "step-21", AttemptID: "attempt-21",
		})
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return within 2s: a lingering grandchild holding the pipe open blocked it")
	}
	elapsed := time.Since(start)

	if runErr != nil {
		t.Fatalf("Run() error = %v, want nil", runErr)
	}
	if result.Status != core.StepFailed {
		// no result event: exit-code path (AC5).
		t.Errorf("Status = %q, want %q", result.Status, core.StepFailed)
	}
	if elapsed > 2*time.Second {
		t.Errorf("Run took %v, want well under the 5s step timeout", elapsed)
	}

	b, ok := blobs.get("runs/run-21/steps/step-21/attempts/attempt-21/transcript.jsonl")
	if !ok || !strings.Contains(string(b), `"subtype":"init"`) {
		t.Fatalf("transcript = %q, want it to contain the line emitted before the direct process exited", string(b))
	}

	var childPID int
	for _, line := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		var spawned struct {
			Type string `json:"type"`
			PID  int    `json:"pid"`
		}
		if json.Unmarshal([]byte(line), &spawned) == nil && spawned.Type == "spawned_detached_child" {
			childPID = spawned.PID
		}
	}
	if childPID == 0 {
		t.Fatal("transcript never reported the spawned detached child's PID")
	}
	deadline := time.Now().Add(2 * time.Second)
	for pidAlive(childPID) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if pidAlive(childPID) {
		t.Errorf("detached grandchild pid %d is still alive after Run returned", childPID)
	}
}

// TestRun_OversizedLineDoesNotStallUntilTimeout writes one oversized
// line, then keeps writing thousands more short lines in a tight loop
// (well past a typical kernel pipe buffer), so the CLI can only finish
// if something is still draining stdout or the process is stopped
// outright. If the reader simply stops draining on the oversized line
// (and nothing else intervenes), the CLI blocks in write() and Run
// would have to wait out the full step timeout; it must instead return
// StepFailed promptly, with the oversized-line error recorded.
func TestRun_OversizedLineDoesNotStallUntilTimeout(t *testing.T) {
	const maxLineSize = 64
	oversized := strings.Repeat("x", maxLineSize+1)
	scriptPath := writeScript(t, fakeScript{Lines: []string{oversized}})

	blobs := newFakeBlobStore()
	executor := host.New(blobs,
		host.WithClaudePath(fakeClaudeBin),
		host.WithMaxLineSize(maxLineSize),
		host.WithTimeout(5*time.Second),
		host.WithGrace(50*time.Millisecond),
		host.WithDrainGrace(50*time.Millisecond),
		host.WithEnv(baseEnv(
			"FAKECLAUDE_SCRIPT="+scriptPath,
			"FAKECLAUDE_KEEP_WRITING_LINES=50000",
		)),
	)

	done := make(chan struct{})
	var result core.StepResult
	var runErr error
	start := time.Now()
	go func() {
		defer close(done)
		result, runErr = executor.Run(context.Background(), core.StepInput{
			WorkDir: t.TempDir(), Prompt: "go",
			RunID: "run-22", StepID: "step-22", AttemptID: "attempt-22",
		})
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return within 2s: the oversized line appears to have stalled the CLI on a full pipe")
	}
	elapsed := time.Since(start)

	if runErr == nil {
		t.Fatal("Run() error = nil, want the oversized-line error")
	}
	if !strings.Contains(runErr.Error(), "exceeds") {
		t.Errorf("Run() error = %v, want it to mention the line exceeding the limit", runErr)
	}
	if result.Status != "" {
		t.Errorf("Status = %q, want the zero value (Run returned a bare error, not a StepResult)", result.Status)
	}
	if elapsed > 2*time.Second {
		t.Errorf("Run took %v, want well under the 5s step timeout", elapsed)
	}
}

// TestRun_StderrTailCapsOversizedLineMemory uses a small configured
// stderr line cap and a line well over it, followed by normal lines.
// bufio.Reader.ReadString (the previous approach) buffers a whole line
// before returning it, so a single huge line, or an endless stream
// with no newline, has unbounded memory; the tail must instead keep
// only a bounded prefix of any one line (plus a truncation marker)
// while still reading -- and discarding -- the rest, with the 50-line
// tail semantics unaffected.
func TestRun_StderrTailCapsOversizedLineMemory(t *testing.T) {
	const lineCap = 64
	huge := strings.Repeat("y", 10*lineCap)
	stderrLines := []string{huge, "after-1", "after-2"}
	scriptPath := writeScript(t, fakeScript{Lines: []string{`{"type":"system"}`}, Stderr: stderrLines})

	blobs := newFakeBlobStore()
	executor := host.New(blobs,
		host.WithClaudePath(fakeClaudeBin),
		host.WithStderrLineCap(lineCap),
		host.WithEnv(baseEnv("FAKECLAUDE_SCRIPT="+scriptPath, "FAKECLAUDE_EXIT=1")),
	)

	result, err := executor.Run(context.Background(), core.StepInput{
		WorkDir: t.TempDir(), Prompt: "go",
		RunID: "run-23", StepID: "step-23", AttemptID: "attempt-23",
	})
	if err != nil {
		t.Fatalf("Run() error = %v, want nil", err)
	}
	if result.Status != core.StepFailed {
		t.Fatalf("Status = %q, want %q", result.Status, core.StepFailed)
	}

	b, ok := blobs.get("runs/run-23/steps/step-23/attempts/attempt-23/stderr-tail.txt")
	if !ok {
		t.Fatal("stderr-tail blob was never written")
	}
	got := strings.Split(string(b), "\n")
	if len(got) != 3 {
		t.Fatalf("got %d lines, want 3: %v", len(got), got)
	}
	if len(got[0]) > lineCap+64 {
		// generous slack for a short truncation marker
		t.Errorf("capped line is %d bytes, want roughly capped at %d: %q", len(got[0]), lineCap, got[0])
	}
	if strings.Contains(got[0], strings.Repeat("y", 10*lineCap)) {
		t.Error("capped line still contains the full oversized content, want it truncated")
	}
	if !strings.HasPrefix(got[0], strings.Repeat("y", lineCap)) {
		t.Errorf("capped line = %q, want it to keep the first %d bytes", got[0], lineCap)
	}
	if got[1] != "after-1" || got[2] != "after-2" {
		t.Errorf("later lines = %v, want [after-1 after-2]", got[1:])
	}
}

// TestRun_StderrTailKeepsBlankLines writes 60 stderr lines, several of
// them blank, and asserts the tail is exactly the last 50 including
// the blank ones. readCappedLine returns an empty slice with no error
// for a line that is only a newline, and the caller skipped appending
// in that case, so a line consisting of nothing but "\n" was silently
// dropped from the tail (the previous bufio.Reader.ReadString approach
// kept it).
func TestRun_StderrTailKeepsBlankLines(t *testing.T) {
	var stderrLines []string
	var want []string
	for i := 0; i < 60; i++ {
		var line string
		if i%5 == 0 {
			line = ""
		} else {
			line = fmt.Sprintf("stderr-line-%d", i)
		}
		stderrLines = append(stderrLines, line)
		want = append(want, line)
	}
	want = want[len(want)-50:]
	scriptPath := writeScript(t, fakeScript{Lines: []string{`{"type":"system"}`}, Stderr: stderrLines})

	blobs := newFakeBlobStore()
	executor := host.New(blobs,
		host.WithClaudePath(fakeClaudeBin),
		host.WithEnv(baseEnv("FAKECLAUDE_SCRIPT="+scriptPath, "FAKECLAUDE_EXIT=1")),
	)

	result, err := executor.Run(context.Background(), core.StepInput{
		WorkDir: t.TempDir(), Prompt: "go",
		RunID: "run-24", StepID: "step-24", AttemptID: "attempt-24",
	})
	if err != nil {
		t.Fatalf("Run() error = %v, want nil", err)
	}
	if result.Status != core.StepFailed {
		t.Fatalf("Status = %q, want %q", result.Status, core.StepFailed)
	}

	b, ok := blobs.get("runs/run-24/steps/step-24/attempts/attempt-24/stderr-tail.txt")
	if !ok {
		t.Fatal("stderr-tail blob was never written")
	}
	got := strings.Split(string(b), "\n")
	if len(got) != len(want) {
		t.Fatalf("got %d lines, want %d: %q", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("line %d = %q, want %q", i, got[i], want[i])
		}
	}
}

// TestRun_TokenLimitStopsStep covers AC3: usage reported mid-stream
// (never only the final result event) that crosses the configured limit
// stops the process tree and reports core.StepTokenLimit with the
// tallied counts. The script sleeps well past the token limit's own
// crossing point, so only the watchdog -- not a natural exit -- can
// explain Run returning promptly.
func TestRun_TokenLimitStopsStep(t *testing.T) {
	lines := []string{
		assistantLine(t, map[string]any{"input_tokens": 10, "output_tokens": 10}),
		assistantLine(t, map[string]any{"input_tokens": 20, "output_tokens": 20}),
	}
	scriptPath := writeScript(t, fakeScript{Lines: lines})
	const grace = 50 * time.Millisecond

	blobs := newFakeBlobStore()
	executor := host.New(blobs,
		host.WithClaudePath(fakeClaudeBin),
		host.WithMaxTokensPerStep(50),
		host.WithGrace(grace),
		host.WithEnv(baseEnv(
			"FAKECLAUDE_SCRIPT="+scriptPath,
			"FAKECLAUDE_SLEEP=5s",
		)),
	)

	start := time.Now()
	result, err := executor.Run(context.Background(), core.StepInput{
		WorkDir:   t.TempDir(),
		Prompt:    "go",
		RunID:     "run-token-limit",
		StepID:    "step-token-limit",
		AttemptID: "attempt-token-limit",
	})
	elapsed := time.Since(start)

	if err != nil {
		t.Fatalf("Run() error = %v, want nil (a token-limit stop returns a nil error)", err)
	}
	if result.Status != core.StepTokenLimit {
		t.Fatalf("Status = %q, want %q", result.Status, core.StepTokenLimit)
	}
	if result.InputTokens != 30 {
		t.Errorf("InputTokens = %d, want 30 (10+20 tallied across both assistant lines)", result.InputTokens)
	}
	if result.OutputTokens != 30 {
		t.Errorf("OutputTokens = %d, want 30 (10+20 tallied across both assistant lines)", result.OutputTokens)
	}
	if elapsed > grace+2*time.Second {
		t.Errorf("Run() took %s, want under grace(%s)+2s (the 5s sleep must never be the reason Run returned)", elapsed, grace)
	}
}

// TestRun_IdleTimeoutStopsStep covers AC5: no stream output for the
// configured idle timeout stops the process tree and reports
// core.StepIdleTimeout. The script emits one line, then goes silent for
// much longer than the idle timeout but well under its own exit.
func TestRun_IdleTimeoutStopsStep(t *testing.T) {
	scriptPath := writeScript(t, fakeScript{Lines: []string{`{"type":"system","subtype":"init"}`}})
	const grace = 50 * time.Millisecond

	blobs := newFakeBlobStore()
	executor := host.New(blobs,
		host.WithClaudePath(fakeClaudeBin),
		host.WithIdleTimeout(30*time.Millisecond),
		host.WithGrace(grace),
		host.WithEnv(baseEnv(
			"FAKECLAUDE_SCRIPT="+scriptPath,
			"FAKECLAUDE_SLEEP=2s",
		)),
	)

	start := time.Now()
	result, err := executor.Run(context.Background(), core.StepInput{
		WorkDir:   t.TempDir(),
		Prompt:    "go",
		RunID:     "run-idle-timeout",
		StepID:    "step-idle-timeout",
		AttemptID: "attempt-idle-timeout",
	})
	elapsed := time.Since(start)

	if err != nil {
		t.Fatalf("Run() error = %v, want nil (an idle-timeout stop returns a nil error)", err)
	}
	if result.Status != core.StepIdleTimeout {
		t.Fatalf("Status = %q, want %q", result.Status, core.StepIdleTimeout)
	}
	if elapsed > 2*time.Second {
		t.Errorf("Run() took %s, want well under the fake's 2s sleep (the idle watchdog should have stopped it early)", elapsed)
	}
}

// TestRun_IdleTimeoutResetsOnOutput covers AC5: output that keeps
// arriving within the idle window, for longer in total than the idle
// timeout, never trips it. Four lines spaced 50ms apart (each gap under
// the 80ms idle timeout) take ~200ms in total, well past the timeout
// itself, followed by a normal successful exit.
func TestRun_IdleTimeoutResetsOnOutput(t *testing.T) {
	lines := []string{
		`{"type":"system","n":1}`,
		`{"type":"system","n":2}`,
		`{"type":"system","n":3}`,
		resultLine(t, map[string]any{"is_error": false, "result": "done", "session_id": "sess-idle-reset"}),
	}
	scriptPath := writeScript(t, fakeScript{Lines: lines})

	blobs := newFakeBlobStore()
	executor := host.New(blobs,
		host.WithClaudePath(fakeClaudeBin),
		host.WithIdleTimeout(80*time.Millisecond),
		host.WithEnv(baseEnv(
			"FAKECLAUDE_SCRIPT="+scriptPath,
			"FAKECLAUDE_EMIT_DELAY=50ms",
		)),
	)

	start := time.Now()
	result, err := executor.Run(context.Background(), core.StepInput{
		WorkDir:   t.TempDir(),
		Prompt:    "go",
		RunID:     "run-idle-reset",
		StepID:    "step-idle-reset",
		AttemptID: "attempt-idle-reset",
	})
	elapsed := time.Since(start)

	if err != nil {
		t.Fatalf("Run() error = %v, want nil", err)
	}
	if result.Status != core.StepSucceeded {
		t.Fatalf("Status = %q, want %q (the idle watchdog must never trip while output keeps arriving)", result.Status, core.StepSucceeded)
	}
	if elapsed < 150*time.Millisecond {
		t.Errorf("Run() took %s, want roughly the full ~200ms emission time (an early return suggests the idle watchdog tripped)", elapsed)
	}
}

// TestRun_CancelPrecedesTokenLimit covers AC6's required minimum: an
// external ctx cancellation takes precedence over an already-tripped
// token watchdog. ctx is cancelled before Run is even called, so
// ctx.Done() is ready for the whole call; the fake CLI's first line
// already crosses a tiny configured token limit, and it sleeps long
// enough afterward that only a watchdog or the cancellation -- never a
// natural exit -- can explain Run returning. Status must be
// StepCancelled, never StepTokenLimit, regardless of which channel a
// non-deterministic select happens to observe ready first.
func TestRun_CancelPrecedesTokenLimit(t *testing.T) {
	scriptPath := writeScript(t, fakeScript{Lines: []string{
		assistantLine(t, map[string]any{"input_tokens": 100}),
	}})

	blobs := newFakeBlobStore()
	executor := host.New(blobs,
		host.WithClaudePath(fakeClaudeBin),
		host.WithMaxTokensPerStep(1),
		host.WithGrace(50*time.Millisecond),
		host.WithEnv(baseEnv(
			"FAKECLAUDE_SCRIPT="+scriptPath,
			"FAKECLAUDE_SLEEP=2s",
		)),
	)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	result, err := executor.Run(ctx, core.StepInput{
		WorkDir:   t.TempDir(),
		Prompt:    "go",
		RunID:     "run-cancel-precedes-token-limit",
		StepID:    "step-cancel-precedes-token-limit",
		AttemptID: "attempt-cancel-precedes-token-limit",
	})

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run() error = %v, want wrapping context.Canceled", err)
	}
	if result.Status != core.StepCancelled {
		t.Fatalf("Status = %q, want %q (cancel must take precedence over an already-tripped token watchdog)", result.Status, core.StepCancelled)
	}
}

// TestRun_TimeoutPrecedesTokenLimit covers the same precedence mechanism
// for the wall-clock step timeout, which the cascade places ahead of
// the token-limit branch (design.md §6). The configured timeout is
// effectively instantaneous, so it has always fired by the time the
// select loop is first evaluated, regardless of whether the
// near-instant token-limit trip also raced into readiness.
func TestRun_TimeoutPrecedesTokenLimit(t *testing.T) {
	scriptPath := writeScript(t, fakeScript{Lines: []string{
		assistantLine(t, map[string]any{"input_tokens": 100}),
	}})

	blobs := newFakeBlobStore()
	executor := host.New(blobs,
		host.WithClaudePath(fakeClaudeBin),
		host.WithMaxTokensPerStep(1),
		host.WithTimeout(1*time.Nanosecond),
		host.WithGrace(50*time.Millisecond),
		host.WithEnv(baseEnv(
			"FAKECLAUDE_SCRIPT="+scriptPath,
			"FAKECLAUDE_SLEEP=2s",
		)),
	)

	result, err := executor.Run(context.Background(), core.StepInput{
		WorkDir:   t.TempDir(),
		Prompt:    "go",
		RunID:     "run-timeout-precedes-token-limit",
		StepID:    "step-timeout-precedes-token-limit",
		AttemptID: "attempt-timeout-precedes-token-limit",
	})

	if err != nil {
		t.Fatalf("Run() error = %v, want nil (a step-owned timeout returns a nil error)", err)
	}
	if result.Status != core.StepTimeout {
		t.Fatalf("Status = %q, want %q (the wall-clock timeout must take precedence over an already-tripped token watchdog)", result.Status, core.StepTimeout)
	}
}

// TestRun_TranscriptSurvivesTokenLimit covers AC7 for the token
// watchdog: every complete line received up through the line that
// tripped the limit is persisted, a line the fake CLI never got to emit
// (because the process was stopped first) is not, and the stderr tail
// written before the stop is still persisted.
func TestRun_TranscriptSurvivesTokenLimit(t *testing.T) {
	lines := []string{
		`{"type":"system","n":1}`,
		`{"type":"system","n":2}`,
		assistantLine(t, map[string]any{"input_tokens": 100}),
		`{"type":"system","n":3}`,
	}
	scriptPath := writeScript(t, fakeScript{Lines: lines, Stderr: []string{"watchdog-stderr"}})

	blobs := newFakeBlobStore()
	executor := host.New(blobs,
		host.WithClaudePath(fakeClaudeBin),
		host.WithMaxTokensPerStep(1),
		host.WithGrace(50*time.Millisecond),
		host.WithEnv(baseEnv(
			"FAKECLAUDE_SCRIPT="+scriptPath,
			"FAKECLAUDE_EMIT_DELAY=100ms",
			"FAKECLAUDE_STDERR_FIRST=1",
			"FAKECLAUDE_SLEEP=2s",
		)),
	)

	const key = "runs/run-transcript-token-limit/steps/step-transcript-token-limit/attempts/attempt-transcript-token-limit/transcript.jsonl"
	result, err := executor.Run(context.Background(), core.StepInput{
		WorkDir:   t.TempDir(),
		Prompt:    "go",
		RunID:     "run-transcript-token-limit",
		StepID:    "step-transcript-token-limit",
		AttemptID: "attempt-transcript-token-limit",
	})
	if err != nil {
		t.Fatalf("Run() error = %v, want nil", err)
	}
	if result.Status != core.StepTokenLimit {
		t.Fatalf("Status = %q, want %q", result.Status, core.StepTokenLimit)
	}

	b, ok := blobs.get(key)
	if !ok {
		t.Fatal("transcript blob was never written")
	}
	got := string(b)
	if !strings.HasSuffix(got, "\n") {
		t.Fatalf("transcript blob does not end with a complete line: %q", got)
	}
	gotLines := strings.Split(strings.TrimRight(got, "\n"), "\n")
	if len(gotLines) != 3 {
		t.Fatalf("transcript has %d lines, want 3 (every complete line through the tripping line): %v", len(gotLines), gotLines)
	}
	for i := 0; i < 3; i++ {
		if gotLines[i] != lines[i] {
			t.Errorf("transcript line %d = %q, want %q", i, gotLines[i], lines[i])
		}
	}
	if strings.Contains(got, `"n":3`) {
		t.Error("transcript contains the line emitted after the stop; the process should have been stopped before it was ever written")
	}

	tailBlob, ok := blobs.get("runs/run-transcript-token-limit/steps/step-transcript-token-limit/attempts/attempt-transcript-token-limit/stderr-tail.txt")
	if !ok {
		t.Fatal("stderr-tail blob was never written (AC7: the stderr tail must survive a watchdog stop)")
	}
	if !strings.Contains(string(tailBlob), "watchdog-stderr") {
		t.Errorf("stderr-tail = %q, want it to contain %q", string(tailBlob), "watchdog-stderr")
	}
}

// TestRun_TranscriptSurvivesIdleTimeout covers AC7 for the idle
// watchdog: every complete line received before the process went
// silent is persisted, and so is the stderr tail written before the
// stop.
func TestRun_TranscriptSurvivesIdleTimeout(t *testing.T) {
	lines := []string{
		`{"type":"system","n":1}`,
		`{"type":"system","n":2}`,
	}
	scriptPath := writeScript(t, fakeScript{Lines: lines, Stderr: []string{"watchdog-stderr"}})

	blobs := newFakeBlobStore()
	executor := host.New(blobs,
		host.WithClaudePath(fakeClaudeBin),
		host.WithIdleTimeout(30*time.Millisecond),
		host.WithGrace(50*time.Millisecond),
		host.WithEnv(baseEnv(
			"FAKECLAUDE_SCRIPT="+scriptPath,
			"FAKECLAUDE_SLEEP=2s",
		)),
	)

	const key = "runs/run-transcript-idle-timeout/steps/step-transcript-idle-timeout/attempts/attempt-transcript-idle-timeout/transcript.jsonl"
	result, err := executor.Run(context.Background(), core.StepInput{
		WorkDir:   t.TempDir(),
		Prompt:    "go",
		RunID:     "run-transcript-idle-timeout",
		StepID:    "step-transcript-idle-timeout",
		AttemptID: "attempt-transcript-idle-timeout",
	})
	if err != nil {
		t.Fatalf("Run() error = %v, want nil", err)
	}
	if result.Status != core.StepIdleTimeout {
		t.Fatalf("Status = %q, want %q", result.Status, core.StepIdleTimeout)
	}

	b, ok := blobs.get(key)
	if !ok {
		t.Fatal("transcript blob was never written")
	}
	got := string(b)
	if !strings.HasSuffix(got, "\n") {
		t.Fatalf("transcript blob does not end with a complete line: %q", got)
	}
	gotLines := strings.Split(strings.TrimRight(got, "\n"), "\n")
	if len(gotLines) != len(lines) {
		t.Fatalf("transcript has %d lines, want %d: %v", len(gotLines), len(lines), gotLines)
	}
	for i, l := range lines {
		if gotLines[i] != l {
			t.Errorf("transcript line %d = %q, want %q", i, gotLines[i], l)
		}
	}

	tailBlob, ok := blobs.get("runs/run-transcript-idle-timeout/steps/step-transcript-idle-timeout/attempts/attempt-transcript-idle-timeout/stderr-tail.txt")
	if !ok {
		t.Fatal("stderr-tail blob was never written (AC7: the stderr tail must survive a watchdog stop)")
	}
	if !strings.Contains(string(tailBlob), "watchdog-stderr") {
		t.Errorf("stderr-tail = %q, want it to contain %q", string(tailBlob), "watchdog-stderr")
	}
}

// TestRun_TokenLimitReasonSurvivesSlowShutdown covers a bug where the
// stop reason was (re)classified only after handle.Stop and the drain
// wait had already run: if the token watchdog is the signal actually
// ready when the select wakes, but the wall-clock timeout fires later
// while the slow-to-terminate process is still being stopped, Run must
// still report the reason that was true at wake time (token_limit), not
// whatever else became true afterward during the stop. The fake CLI
// ignores SIGTERM so handle.Stop blocks out the whole grace period,
// comfortably longer than the configured step timeout.
func TestRun_TokenLimitReasonSurvivesSlowShutdown(t *testing.T) {
	scriptPath := writeScript(t, fakeScript{Lines: []string{
		assistantLine(t, map[string]any{"input_tokens": 100}),
	}})
	const grace = 200 * time.Millisecond

	blobs := newFakeBlobStore()
	executor := host.New(blobs,
		host.WithClaudePath(fakeClaudeBin),
		host.WithMaxTokensPerStep(1),
		host.WithTimeout(20*time.Millisecond),
		host.WithGrace(grace),
		host.WithEnv(baseEnv(
			"FAKECLAUDE_SCRIPT="+scriptPath,
			"FAKECLAUDE_IGNORE_TERM=1",
			"FAKECLAUDE_SLEEP=2s",
		)),
	)

	result, err := executor.Run(context.Background(), core.StepInput{
		WorkDir:   t.TempDir(),
		Prompt:    "go",
		RunID:     "run-token-limit-slow-stop",
		StepID:    "step-token-limit-slow-stop",
		AttemptID: "attempt-token-limit-slow-stop",
	})
	if err != nil {
		t.Fatalf("Run() error = %v, want nil", err)
	}
	if result.Status != core.StepTokenLimit {
		t.Fatalf("Status = %q, want %q (the reason must be frozen at the moment the select woke, not reclassified after the slow stop let the wall-clock timeout also fire)", result.Status, core.StepTokenLimit)
	}
}

// TestRun_QuickExitAfterTokenLimitStillReportsTokenLimit covers a bug
// where a process that happened to exit on its own (writing a normal
// result line and exiting 0) right after an over-limit usage line
// bypassed the token watchdog entirely: the waitDone/drained exit path
// called finish() directly without ever checking whether the limit had
// already been crossed. Run with -count=20 to confirm this is
// deterministic, not a race that only sometimes trips.
func TestRun_QuickExitAfterTokenLimitStillReportsTokenLimit(t *testing.T) {
	lines := []string{
		assistantLine(t, map[string]any{"input_tokens": 100}),
		resultLine(t, map[string]any{"is_error": false, "result": "done", "session_id": "sess-quick-exit"}),
	}
	scriptPath := writeScript(t, fakeScript{Lines: lines})

	blobs := newFakeBlobStore()
	executor := host.New(blobs,
		host.WithClaudePath(fakeClaudeBin),
		host.WithMaxTokensPerStep(1),
		host.WithEnv(baseEnv("FAKECLAUDE_SCRIPT="+scriptPath)),
	)

	result, err := executor.Run(context.Background(), core.StepInput{
		WorkDir:   t.TempDir(),
		Prompt:    "go",
		RunID:     "run-quick-exit-token-limit",
		StepID:    "step-quick-exit-token-limit",
		AttemptID: "attempt-quick-exit-token-limit",
	})
	if err != nil {
		t.Fatalf("Run() error = %v, want nil", err)
	}
	if result.Status != core.StepTokenLimit {
		t.Fatalf("Status = %q, want %q (a process that exits on its own right after crossing the limit must still report the watchdog, not success)", result.Status, core.StepTokenLimit)
	}
	if result.InputTokens != 100 {
		t.Errorf("InputTokens = %d, want 100", result.InputTokens)
	}
}

// failingPutBlobStore wraps a core.BlobStore and fails every Put whose
// key matches substr, succeeding for every other key (so metadata can
// still be written during Run's startup).
type failingPutBlobStore struct {
	core.BlobStore
	substr string
}

func (s *failingPutBlobStore) Put(ctx context.Context, key string, data io.Reader) error {
	if strings.Contains(key, s.substr) {
		return fmt.Errorf("failingPutBlobStore: Put %q: injected failure", key)
	}
	return s.BlobStore.Put(ctx, key, data)
}

// TestRun_TranscriptWriteFailureDuringTokenLimitReturnsError covers a
// bug where the token-limit signal fired before the transcript Put for
// the limit-crossing line, so a BlobStore whose Put fails for that line
// still produced a clean, nil-error token_limit result -- silently
// swallowing the write failure. A failed persist must surface as the
// run's error, like finish() already does on the no-result-event exit
// path.
func TestRun_TranscriptWriteFailureDuringTokenLimitReturnsError(t *testing.T) {
	scriptPath := writeScript(t, fakeScript{Lines: []string{
		assistantLine(t, map[string]any{"input_tokens": 100}),
	}})

	inner := newFakeBlobStore()
	blobs := &failingPutBlobStore{BlobStore: inner, substr: "transcript.jsonl"}
	executor := host.New(blobs,
		host.WithClaudePath(fakeClaudeBin),
		host.WithMaxTokensPerStep(1),
		host.WithGrace(50*time.Millisecond),
		host.WithEnv(baseEnv(
			"FAKECLAUDE_SCRIPT="+scriptPath,
			"FAKECLAUDE_SLEEP=2s",
		)),
	)

	result, err := executor.Run(context.Background(), core.StepInput{
		WorkDir:   t.TempDir(),
		Prompt:    "go",
		RunID:     "run-token-limit-put-fails",
		StepID:    "step-token-limit-put-fails",
		AttemptID: "attempt-token-limit-put-fails",
	})
	if err == nil {
		t.Fatalf("Run() error = nil, want the injected transcript Put failure, not a clean %q", core.StepTokenLimit)
	}
	if !strings.Contains(err.Error(), "injected failure") {
		t.Errorf("Run() error = %v, want it to mention the injected transcript Put failure", err)
	}
	if result.Status == core.StepTokenLimit {
		t.Errorf("Status = %q, want the zero value (a transcript write failure must not be reported as a clean token-limit stop)", result.Status)
	}
}

// TestRun_WatchdogStopKillsWholeTree covers AC3's "process tree": a
// token-limit stop must kill a spawned child, not only the directly
// started process.
func TestRun_WatchdogStopKillsWholeTree(t *testing.T) {
	control := exec.Command(fakeClaudeBin) //nolint:gosec // fixed test fixture binary
	control.Env = append(os.Environ(), "FAKECLAUDE_SCRIPT=", "FAKECLAUDE_SLEEP=30s")
	control.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := control.Start(); err != nil {
		t.Fatalf("start unrelated control: %v", err)
	}
	t.Cleanup(func() {
		_ = control.Process.Kill()
		_ = control.Wait()
	})
	controlPID := control.Process.Pid
	controlPGID, err := syscall.Getpgid(controlPID)
	if err != nil {
		t.Fatalf("control PGID: %v", err)
	}
	testPGID, err := syscall.Getpgid(os.Getpid())
	if err != nil {
		t.Fatalf("test PGID: %v", err)
	}
	if controlPGID != controlPID || controlPGID == testPGID {
		t.Fatalf("control PGID = %d, control PID = %d, test PGID = %d", controlPGID, controlPID, testPGID)
	}
	if !procs.IsAlive(controlPID) {
		t.Fatal("unrelated control died before watchdog stop")
	}

	scriptPath := writeScript(t, fakeScript{Lines: []string{
		assistantLine(t, map[string]any{"input_tokens": 100}),
	}})
	const grace = 100 * time.Millisecond

	blobs := newFakeBlobStore()
	executor := host.New(blobs,
		host.WithClaudePath(fakeClaudeBin),
		host.WithMaxTokensPerStep(1),
		host.WithGrace(grace),
		host.WithEnv(baseEnv(
			"FAKECLAUDE_SCRIPT="+scriptPath,
			"FAKECLAUDE_SLEEP=5s",
			"FAKECLAUDE_SPAWN_CHILD=1",
		)),
	)

	const key = "runs/run-watchdog-kills-tree/steps/step-watchdog-kills-tree/attempts/attempt-watchdog-kills-tree/transcript.jsonl"
	ctx := context.Background()
	done := make(chan struct{})
	var result core.StepResult
	var runErr error
	go func() {
		defer close(done)
		result, runErr = executor.Run(ctx, core.StepInput{
			WorkDir:   t.TempDir(),
			Prompt:    "go",
			RunID:     "run-watchdog-kills-tree",
			StepID:    "step-watchdog-kills-tree",
			AttemptID: "attempt-watchdog-kills-tree",
		})
	}()

	var childPID int
	deadline := time.Now().Add(5 * time.Second)
	for childPID == 0 {
		if b, ok := blobs.get(key); ok {
			for _, line := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
				var spawned struct {
					Type string `json:"type"`
					PID  int    `json:"pid"`
				}
				if json.Unmarshal([]byte(line), &spawned) == nil && spawned.Type == "spawned_child" {
					childPID = spawned.PID
				}
			}
		}
		if childPID != 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for the spawned-child transcript line")
		}
		time.Sleep(5 * time.Millisecond)
	}

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after the token watchdog should have tripped")
	}

	if runErr != nil {
		t.Fatalf("Run() error = %v, want nil", runErr)
	}
	if result.Status != core.StepTokenLimit {
		t.Fatalf("Status = %q, want %q", result.Status, core.StepTokenLimit)
	}
	if procs.IsAlive(childPID) {
		t.Errorf("spawned child pid %d is still alive after the token-limit stop", childPID)
	}
	if !procs.IsAlive(controlPID) {
		t.Error("unrelated control died during watchdog stop")
	}
}

// TestRun_ExitPathPrecedence is a table-driven test over the "direct
// process already exited" branch of Run: every scenario here has the
// fake CLI exit on its own (no sleep keeping it alive), and differs only
// in how slow the BlobStore's Put is relative to the watchdog windows,
// exercising both halves of the exit path's precedence contract --
// a watchdog that truly tripped before exit must still be reported
// (even if persistence afterward is slow enough to miss drainGrace),
// and persistence alone being slow must never manufacture a watchdog
// trip for a process that already finished cleanly.
func TestRun_ExitPathPrecedence(t *testing.T) {
	type exitPathCase struct {
		name  string
		setup func(t *testing.T) (*host.Executor, core.StepInput)
		check func(t *testing.T, result core.StepResult, err error)
	}

	cases := []exitPathCase{
		{
			// Bug: the drainGrace branch (forceStopAndClose then
			// finish()) never checked the watchdogs, so a transcript
			// Put slower than drainGrace for the limit-crossing line
			// let a token-limit stop be reported as a plain result.
			name: "slow_put_past_drain_grace_still_reports_token_limit",
			setup: func(t *testing.T) (*host.Executor, core.StepInput) {
				scriptPath := writeScript(t, fakeScript{Lines: []string{
					assistantLine(t, map[string]any{"input_tokens": 100}),
				}})
				blobs := &slowBlobStore{BlobStore: newFakeBlobStore(), delay: 300 * time.Millisecond}
				executor := host.New(blobs,
					host.WithClaudePath(fakeClaudeBin),
					host.WithMaxTokensPerStep(1),
					host.WithDrainGrace(30*time.Millisecond),
					host.WithEnv(baseEnv("FAKECLAUDE_SCRIPT="+scriptPath)),
				)
				return executor, core.StepInput{
					WorkDir: t.TempDir(), Prompt: "go",
					RunID: "run-exit-drain-grace", StepID: "step-exit-drain-grace", AttemptID: "attempt-exit-drain-grace",
				}
			},
			check: func(t *testing.T, result core.StepResult, err error) {
				if err != nil {
					t.Fatalf("Run() error = %v, want nil", err)
				}
				if result.Status != core.StepTokenLimit {
					t.Fatalf("Status = %q, want %q (a watchdog trip must survive persistence slower than drainGrace)", result.Status, core.StepTokenLimit)
				}
			},
		},
		{
			// Bug: idle kept ticking through the post-exit drain, so a
			// transcript Put slower than the idle window flipped a
			// normal completion into idle_timeout even though the CLI
			// had already finished.
			name: "slow_put_after_normal_completion_does_not_report_idle",
			setup: func(t *testing.T) (*host.Executor, core.StepInput) {
				scriptPath := writeScript(t, fakeScript{Lines: []string{
					resultLine(t, map[string]any{"is_error": false, "result": "done", "session_id": "sess-exit-idle"}),
				}})
				blobs := &slowBlobStore{BlobStore: newFakeBlobStore(), delay: 300 * time.Millisecond}
				executor := host.New(blobs,
					host.WithClaudePath(fakeClaudeBin),
					host.WithIdleTimeout(50*time.Millisecond),
					host.WithEnv(baseEnv("FAKECLAUDE_SCRIPT="+scriptPath)),
				)
				return executor, core.StepInput{
					WorkDir: t.TempDir(), Prompt: "go",
					RunID: "run-exit-idle-false-positive", StepID: "step-exit-idle-false-positive", AttemptID: "attempt-exit-idle-false-positive",
				}
			},
			check: func(t *testing.T, result core.StepResult, err error) {
				if err != nil {
					t.Fatalf("Run() error = %v, want nil", err)
				}
				if result.Status != core.StepSucceeded {
					t.Fatalf("Status = %q, want %q (slow post-exit persistence must not retroactively trip idle; idle only applies while the process is alive)", result.Status, core.StepSucceeded)
				}
			},
		},
		{
			// Baseline: a fast, unremarkable completion on the exit
			// path must keep reporting success, proving the two fixes
			// above did not change the common case.
			name: "fast_normal_completion_reports_succeeded",
			setup: func(t *testing.T) (*host.Executor, core.StepInput) {
				scriptPath := writeScript(t, fakeScript{Lines: []string{
					resultLine(t, map[string]any{"is_error": false, "result": "done", "session_id": "sess-exit-fast"}),
				}})
				executor := host.New(newFakeBlobStore(),
					host.WithClaudePath(fakeClaudeBin),
					host.WithEnv(baseEnv("FAKECLAUDE_SCRIPT="+scriptPath)),
				)
				return executor, core.StepInput{
					WorkDir: t.TempDir(), Prompt: "go",
					RunID: "run-exit-fast", StepID: "step-exit-fast", AttemptID: "attempt-exit-fast",
				}
			},
			check: func(t *testing.T, result core.StepResult, err error) {
				if err != nil {
					t.Fatalf("Run() error = %v, want nil", err)
				}
				if result.Status != core.StepSucceeded {
					t.Fatalf("Status = %q, want %q", result.Status, core.StepSucceeded)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			executor, input := tc.setup(t)
			result, err := executor.Run(context.Background(), input)
			tc.check(t, result, err)
		})
	}
}

// TestRun_ExitPathStopsSpawnedChildOnTokenLimit covers AC3's "process
// tree" on the exit path specifically: the parent writes an over-limit
// line and exits immediately (no sleep), while a child it spawned
// closes its own stdout/stderr (so drained() can fire without waiting
// on it) and keeps running on its own. The exit-path watchdog branch
// must still stop the whole process group, not just report the status.
func TestRun_ExitPathStopsSpawnedChildOnTokenLimit(t *testing.T) {
	scriptPath := writeScript(t, fakeScript{Lines: []string{
		assistantLine(t, map[string]any{"input_tokens": 100}),
	}})
	const grace = 100 * time.Millisecond

	blobs := newFakeBlobStore()
	executor := host.New(blobs,
		host.WithClaudePath(fakeClaudeBin),
		host.WithMaxTokensPerStep(1),
		host.WithGrace(grace),
		host.WithEnv(baseEnv(
			"FAKECLAUDE_SCRIPT="+scriptPath,
			"FAKECLAUDE_SPAWN_CHILD=1",
			"FAKECLAUDE_CHILD_SLEEP=5s",
		)),
	)

	result, err := executor.Run(context.Background(), core.StepInput{
		WorkDir:   t.TempDir(),
		Prompt:    "go",
		RunID:     "run-exit-path-kills-child",
		StepID:    "step-exit-path-kills-child",
		AttemptID: "attempt-exit-path-kills-child",
	})
	if err != nil {
		t.Fatalf("Run() error = %v, want nil", err)
	}
	if result.Status != core.StepTokenLimit {
		t.Fatalf("Status = %q, want %q", result.Status, core.StepTokenLimit)
	}

	const key = "runs/run-exit-path-kills-child/steps/step-exit-path-kills-child/attempts/attempt-exit-path-kills-child/transcript.jsonl"
	b, ok := blobs.get(key)
	if !ok {
		t.Fatalf("transcript blob %q not found", key)
	}
	var childPID int
	for _, line := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		var spawned struct {
			Type string `json:"type"`
			PID  int    `json:"pid"`
		}
		if json.Unmarshal([]byte(line), &spawned) == nil && spawned.Type == "spawned_child" {
			childPID = spawned.PID
		}
	}
	if childPID == 0 {
		t.Fatal("transcript did not contain a spawned_child line")
	}

	deadline := time.Now().Add(grace + 2*time.Second)
	for procs.IsAlive(childPID) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if procs.IsAlive(childPID) {
		t.Errorf("spawned child pid %d is still alive after the exit-path token-limit stop", childPID)
	}
}
