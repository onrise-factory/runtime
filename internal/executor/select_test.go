package executor_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/config"
	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/executor"
	"github.com/onrise-factory/runtime/internal/executor/host"
	"github.com/onrise-factory/runtime/internal/executor/sbx"
	"github.com/onrise-factory/runtime/internal/executor/srt"
	"github.com/onrise-factory/runtime/internal/ownership"
	"github.com/onrise-factory/runtime/internal/testkit/fakeagent"
)

// fakeBlobStore is a no-op core.BlobStore: Select never needs to touch
// it, it just has to type-check as one.
type fakeBlobStore struct{}

func (fakeBlobStore) Put(context.Context, string, io.Reader) error { return nil }
func (fakeBlobStore) Get(context.Context, string) (io.ReadCloser, error) {
	return nil, core.ErrNotFound
}
func (fakeBlobStore) Exists(context.Context, string) (bool, error) { return false, nil }

func TestSelect_Level0ReturnsWorkingHostExecutor(t *testing.T) {
	exec, err := executor.Select(0, fakeBlobStore{}, t.TempDir())
	if err != nil {
		t.Fatalf("Select(0): %v", err)
	}
	if exec == nil {
		t.Fatal("Select(0) executor = nil, want non-nil")
	}
	if _, ok := exec.(*host.Executor); !ok {
		t.Errorf("Select(0) executor type = %T, want *host.Executor", exec)
	}
}

// TestSelect_Level0RejectsEmptyHome proves Select(0, ...) refuses an
// empty home outright rather than silently building a host executor
// that can derive no trusted fenced dir/permit at all.
func TestSelect_Level0RejectsEmptyHome(t *testing.T) {
	exec, err := executor.Select(0, fakeBlobStore{}, "")
	if exec != nil {
		t.Errorf("Select(0, \"\") executor = %v, want nil", exec)
	}
	if err == nil {
		t.Fatal("Select(0, \"\") error = nil, want non-nil")
	}
}

func TestSelect_UnsupportedLevelReturnsExactNotAvailableMessage(t *testing.T) {
	for _, level := range []int{3} {
		t.Run(fmt.Sprintf("level=%d", level), func(t *testing.T) {
			exec, err := executor.Select(level, fakeBlobStore{}, t.TempDir())
			if exec != nil {
				t.Errorf("Select(%d) executor = %v, want nil", level, exec)
			}
			if err == nil {
				t.Fatalf("Select(%d) error = nil, want non-nil", level)
			}
			want := fmt.Sprintf("sandbox level %d is not available in this build", level)
			if err.Error() != want {
				t.Errorf("Select(%d) error = %q, want exactly %q", level, err.Error(), want)
			}
		})
	}
}

func TestSelectLevel2AndAllowHosts(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "sbx"), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil { //nolint:gosec // test executable, as in srt_test.go
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	home := t.TempDir()
	store, err := config.Load(config.WithHome(home))
	if err != nil {
		t.Fatal(err)
	}
	hosts, err := store.AllowHosts()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"api.anthropic.com", "platform.claude.com", "api.openai.com", "chatgpt.com", "github.com"} {
		found := false
		for _, got := range hosts {
			if got == want {
				found = true
			}
		}
		if !found {
			t.Errorf("default lacks %s: %v", want, hosts)
		}
	}
	got, err := executor.Select(2, fakeBlobStore{}, home)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got.(*sbx.Executor); !ok {
		t.Fatalf("executor type %T", got)
	}
	if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte("executor:\n  allow_hosts: [localhost]\n  srt:\n    allowedDomains: [example.com]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := config.Load(config.WithHome(home)); err == nil {
		t.Fatal("accepted loopback")
	}
}

func TestSelectLevel2DependencyError(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	got, err := executor.Select(2, fakeBlobStore{}, t.TempDir())
	if got != nil || !errors.Is(err, sbx.ErrDependency) {
		t.Fatalf("Select(2) = %v, %v", got, err)
	}
	var dependency *sbx.DependencyError
	if !errors.As(err, &dependency) || dependency.ExitCode() != 2 {
		t.Fatalf("exit class = %v", err)
	}
}

func selectTools(t *testing.T, missing string) {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{"srt", "node", "bwrap", "socat", "rg"} {
		if name == missing {
			continue
		}
		body := "#!/bin/sh\nexit 0\n"
		if name == "node" {
			body = "#!/bin/sh\necho v22.12.0\n"
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0700); err != nil { //nolint:gosec // test executable
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
}
func TestSelect_Level1ReturnsSRTExecutor(t *testing.T) {
	selectTools(t, "")
	got, err := executor.Select(1, fakeBlobStore{}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got.(*srt.Executor); !ok {
		t.Fatalf("executor type %T", got)
	}
}
func TestSelect_Level1DependencyErrors(t *testing.T) {
	cases := []struct {
		name string
		want error
	}{{"srt", srt.ErrSRTNotFound}, {"node", srt.ErrNodeUnavailable}}
	if runtime.GOOS == "linux" {
		cases = append(cases, struct {
			name string
			want error
		}{"bwrap", srt.ErrBwrapNotFound}, struct {
			name string
			want error
		}{"socat", srt.ErrSocatNotFound}, struct {
			name string
			want error
		}{"rg", srt.ErrRGNotFound})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			selectTools(t, tc.name)
			got, err := executor.Select(1, fakeBlobStore{}, t.TempDir())
			if got != nil || !errors.Is(err, tc.want) {
				t.Fatalf("got %v, %v; want %v", got, err, tc.want)
			}
			var dep *srt.DependencyError
			if !errors.As(err, &dep) || dep.ExitCode() != 2 {
				t.Fatalf("error code: %v", err)
			}
		})
	}
}

// TestSelect_Level0ActivatesRealFencedLaunchByDefault proves Factory
// #100's activation at the one production entry point that builds the
// real host executor: Select(0, ...) -- no flag, no test-only switch --
// derives a fresh ownership dir and permit from the step's own
// AttemptID/StepID (host.WithFencedHome) and runs the agent through the
// real procs.LaunchFenced path, leaving durable ownership evidence
// behind at exactly the path (ownership.LaunchDir) Engine.Recover's own
// managed-attempt admission later reads back.
func TestSelect_Level0ActivatesRealFencedLaunchByDefault(t *testing.T) {
	home := t.TempDir()
	binary := filepath.Join(t.TempDir(), "fakeagent")
	cmd := exec.Command("go", "build", "-o", binary, "../testkit/fakeagent/cmd/fakeagent") //nolint:gosec // fixed args building this repo's own test fixture
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build fakeagent: %v: %s", err, out)
	}
	script := filepath.Join(t.TempDir(), "script.json")
	content := `{"steps":[{"kind":"jsonl","line":{"type":"result","subtype":"success","is_error":false,"result":"ok"}}]}`
	if err := os.WriteFile(script, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	launcher := filepath.Join(binDir, "claude")
	launcherScript := fmt.Sprintf("#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then echo fake-1; exit 0; fi\nexec %q \"$@\"\n", binary)
	if err := os.WriteFile(launcher, []byte(launcherScript), 0o700); err != nil { //nolint:gosec // this temporary launcher must be executable and contains no credential
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)
	t.Setenv(fakeagent.ScriptEnv, script)

	selected, err := executor.Select(0, fakeBlobStore{}, home)
	if err != nil {
		t.Fatalf("Select(0): %v", err)
	}
	input := core.StepInput{WorkDir: t.TempDir(), Prompt: "hello", RunID: "r1", StepID: "0/run_agent", AttemptID: "a1"}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	result, err := selected.Run(ctx, input)
	if err != nil || result.Status != core.StepSucceeded {
		t.Fatalf("Run: result=%+v err=%v", result, err)
	}

	launchDir, err := ownership.LaunchDir(home, "a1", "0/run_agent")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(launchDir); err != nil {
		t.Fatalf("real fenced launch left no ownership evidence at %s: %v", launchDir, err)
	}
	generation, fresh, err := ownership.ReserveGeneration(home, "a1")
	if err != nil {
		t.Fatal(err)
	}
	if generation == 0 || fresh {
		t.Fatalf("generation = %d fresh = %v, want a durable, already-minted value", generation, fresh)
	}
}

func TestSelect_OtherLevelsAlsoRejected(t *testing.T) {
	exec, err := executor.Select(5, fakeBlobStore{}, t.TempDir())
	if exec != nil {
		t.Errorf("Select(5) executor = %v, want nil", exec)
	}
	want := "sandbox level 5 is not available in this build"
	if err == nil || err.Error() != want {
		t.Errorf("Select(5) error = %v, want exactly %q", err, want)
	}
}
