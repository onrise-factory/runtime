package host_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/executor/host"
)

// fakeClaudeBin is the path to the fakeclaude binary, built once by
// TestMain.
var fakeClaudeBin string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "fakeclaude")
	if err != nil {
		fmt.Fprintln(os.Stderr, "fakeclaude: creating temp dir:", err)
		os.Exit(1)
	}
	defer os.RemoveAll(dir)

	fakeClaudeBin = filepath.Join(dir, "fakeclaude")
	cmd := exec.Command("go", "build", "-o", fakeClaudeBin, "./testdata/fakeclaude") //nolint:gosec // test-only: fixed args building this package's own testdata
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "fakeclaude: build failed:", err)
		os.Exit(1)
	}

	os.Exit(m.Run())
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

// baseEnv returns the real process environment plus extra "KEY=VALUE"
// entries, for tests that only need to add a couple of FAKECLAUDE_* vars
// on top of a normal environment.
func baseEnv(extra ...string) []string {
	env := append([]string(nil), os.Environ()...)
	return append(env, extra...)
}

func TestRun_Argv(t *testing.T) {
	scriptPath := writeScript(t, fakeScript{Lines: []string{`{"type":"system"}`}})
	argvOut := filepath.Join(t.TempDir(), "argv.txt")

	blobs := newFakeBlobStore()
	executor := host.New(blobs,
		host.WithClaudePath(fakeClaudeBin),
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

	got, err := os.ReadFile(argvOut)
	if err != nil {
		t.Fatalf("reading argv-out: %v", err)
	}
	wantArgv := []string{"-p", "--output-format", "stream-json", "--verbose"}
	if string(got) != strings.Join(wantArgv, "\n") {
		t.Errorf("argv = %q, want %q", strings.Split(string(got), "\n"), wantArgv)
	}
}
