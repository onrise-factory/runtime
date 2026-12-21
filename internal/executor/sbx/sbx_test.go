package sbx

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/blob/fs"
	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/store/sqlite"
)

func fake(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "sbx")
	out, err := exec.Command("go", "build", "-o", bin, "./testdata/fakesbx").CombinedOutput() //nolint:gosec // fixed test fixture build, as in srt_test.go
	if err != nil {
		t.Fatalf("build fake: %v: %s", err, out)
	}
	t.Setenv("PATH", dir)
	log := filepath.Join(dir, "calls.jsonl")
	t.Setenv("FAKE_SBX_LOG", log)
	return log
}

func TestRunStreamsAndForwardsCredentials(t *testing.T) {
	log := fake(t)
	store, err := sqlite.Open(context.Background(), sqlite.WithRoot(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	}()
	ctx := context.Background()
	if err := store.WithTx(ctx, func(tx core.StoreTx) error {
		if err := tx.CreateRun(ctx, core.Run{ID: "run-stream", Factory: "test", CreatedAt: time.Now()}); err != nil {
			return err
		}
		return tx.RecordAttemptIntent(ctx, "run-stream", core.Attempt{ID: "attempt-stream", StartedAt: time.Now()})
	}); err != nil {
		t.Fatal(err)
	}
	blobs, err := fs.New(fs.WithRoot(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_SBX_STREAM", "1")
	t.Setenv("CODEX_HOME", "/guest/codex")
	credential := filepath.Join(t.TempDir(), "forwarded-credential")
	if err := os.WriteFile(credential, []byte("secret-sentinel"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_SBX_CREDENTIAL", credential)
	e, err := New(blobs, store, nil)
	if err != nil {
		t.Fatal(err)
	}
	checkCredential := watchCredential(t, credential)
	input := core.StepInput{RunID: "run-stream", StepID: "run_agent", AttemptID: "attempt-stream", WorkDir: t.TempDir(), Args: []string{"codex"}}
	done := make(chan error, 1)
	start := time.Now()
	go func() { _, err := e.Run(ctx, input); done <- err }()
	key := "runs/run-stream/steps/run_agent/attempts/attempt-stream/transcript.jsonl"
	for {
		r, err := blobs.Get(ctx, key)
		if err == nil {
			data, readErr := io.ReadAll(r)
			_ = r.Close()
			if readErr != nil {
				t.Fatal(readErr)
			}
			if string(data) == "{\"type\":\"message\"}\n" {
				break
			}
		}
		if time.Since(start) >= 2*time.Second {
			t.Fatal("complete line not visible within 2s")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	checkCredential()
	all := calls(t, log)
	if !strings.Contains(strings.Join(all[2], " "), "-e CODEX_HOME=/guest/codex") {
		t.Fatalf("codex env missing: %v", all)
	}
	if strings.Contains(strings.Join(all[1], " "), credential) {
		t.Fatal("credential path passed to sbx")
	}
}

func TestCancelTimeoutAndSweep(t *testing.T) {
	for _, tc := range []struct {
		name    string
		timeout bool
	}{{"cancel", false}, {"timeout", true}} {
		t.Run(tc.name, func(t *testing.T) {
			log := fake(t)
			t.Setenv("FAKE_SBX_NAMES", "onrise-old\nforeign\n")
			t.Setenv("FAKE_SBX_HANG", "1")
			store, err := sqlite.Open(context.Background(), sqlite.WithRoot(t.TempDir()))
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := store.Close(); err != nil {
					t.Error(err)
				}
			}()
			ctx := context.Background()
			if err := store.WithTx(ctx, func(tx core.StoreTx) error {
				if err := tx.CreateRun(ctx, core.Run{ID: "run-stop", Factory: "test", CreatedAt: time.Now()}); err != nil {
					return err
				}
				return tx.RecordAttemptIntent(ctx, "run-stop", core.Attempt{ID: "attempt-stop", StartedAt: time.Now()})
			}); err != nil {
				t.Fatal(err)
			}
			e, err := New(nil, store, nil)
			if err != nil {
				t.Fatal(err)
			}
			callList := calls(t, log)
			if len(callList) != 2 || strings.Join(callList[1], " ") != "rm --force onrise-old" {
				t.Fatalf("sweep: %v", callList)
			}
			if tc.timeout {
				e.SetStepTimeout(100 * time.Millisecond)
			}
			runCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			time.AfterFunc(150*time.Millisecond, cancel)
			start := time.Now()
			result, err := e.Run(runCtx, core.StepInput{RunID: "run-stop", StepID: "run_agent", AttemptID: "attempt-stop", WorkDir: t.TempDir()})
			if time.Since(start) > 30*time.Second {
				t.Fatal("cleanup exceeded 30s")
			}
			if tc.timeout {
				if err != nil || result.Status != core.StepTimeout {
					t.Fatalf("timeout = %v, %v", result, err)
				}
			} else if !errors.Is(err, context.Canceled) || result.Status != core.StepCancelled {
				t.Fatalf("cancel = %v, %v", result, err)
			}
			last := calls(t, log)
			if strings.Join(last[len(last)-1], " ") != "rm --force onrise-run-stop-attempt-stop" {
				t.Fatalf("no cleanup: %v", last)
			}
			for _, args := range last {
				if strings.Join(args, " ") == "rm --force foreign" {
					t.Fatal("removed foreign sandbox")
				}
			}
		})
	}
}

func TestSbxDependencyAndDeniedNetwork(t *testing.T) {
	t.Run("missing", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		_, err := New(nil, nil, nil)
		var dependency *DependencyError
		if !errors.Is(err, ErrDependency) || !errors.As(err, &dependency) || dependency.ExitCode() != 2 {
			t.Fatalf("dependency = %v", err)
		}
		if !strings.HasSuffix(err.Error(), "run `onrise doctor`") {
			t.Fatalf("missing doctor hint: %v", err)
		}
		if !strings.Contains(err.Error(), "sbx login") || !strings.Contains(err.Error(), "sbx policy init") || !strings.Contains(err.Error(), "/login") {
			t.Fatalf("hints = %v", err)
		}
	})
	t.Run("hypervisor", func(t *testing.T) {
		fake(t)
		t.Setenv("FAKE_SBX_HYPERVISOR", "1")
		_, err := New(nil, nil, nil)
		var dependency *DependencyError
		if !errors.Is(err, ErrDependency) || !errors.As(err, &dependency) || dependency.ExitCode() != 2 {
			t.Fatalf("dependency = %v", err)
		}
		if !strings.HasSuffix(err.Error(), "run `onrise doctor`") {
			t.Fatalf("missing doctor hint: %v", err)
		}
	})
	t.Run("denied", func(t *testing.T) {
		log := fake(t)
		t.Setenv("FAKE_SBX_DENY", "1")
		store, err := sqlite.Open(context.Background(), sqlite.WithRoot(t.TempDir()))
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := store.Close(); err != nil {
				t.Error(err)
			}
		}()
		ctx := context.Background()
		if err := store.WithTx(ctx, func(tx core.StoreTx) error {
			if err := tx.CreateRun(ctx, core.Run{ID: "run-deny", Factory: "test", CreatedAt: time.Now()}); err != nil {
				return err
			}
			return tx.RecordAttemptIntent(ctx, "run-deny", core.Attempt{ID: "attempt-deny", StartedAt: time.Now()})
		}); err != nil {
			t.Fatal(err)
		}
		e, err := New(nil, store, []string{"api.anthropic.com"})
		if err != nil {
			t.Fatal(err)
		}
		_, err = e.Run(ctx, core.StepInput{RunID: "run-deny", StepID: "run_agent", AttemptID: "attempt-deny", WorkDir: t.TempDir()})
		if !errors.Is(err, ErrNetworkDenied) || !strings.Contains(err.Error(), "api.anthropic.com") {
			t.Fatalf("network error = %v", err)
		}
		for _, argv := range calls(t, log) {
			if strings.Contains(strings.Join(argv, " "), "approval respond") {
				t.Fatal("answered approval")
			}
		}
	})
}

func calls(t *testing.T, path string) [][]string {
	t.Helper()
	data, err := os.ReadFile(path) //nolint:gosec // test-owned call log under t.TempDir(), as in host_test.go
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var result [][]string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var args []string
		if err := json.Unmarshal([]byte(line), &args); err != nil {
			t.Fatal(err)
		}
		result = append(result, args)
	}
	return result
}

func TestRunSandboxLifecycle(t *testing.T) {
	log := fake(t)
	store, err := sqlite.Open(context.Background(), sqlite.WithRoot(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	}()
	if err := store.WithTx(context.Background(), func(tx core.StoreTx) error {
		if err := tx.CreateRun(context.Background(), core.Run{ID: "Run-1", Factory: "test", CreatedAt: time.Now()}); err != nil {
			return err
		}
		return tx.RecordAttemptIntent(context.Background(), "Run-1", core.Attempt{ID: "Attempt-1", StartedAt: time.Now()})
	}); err != nil {
		t.Fatal(err)
	}
	e, err := New(nil, store, []string{"api.anthropic.com"})
	if err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	got, err := e.Run(context.Background(), core.StepInput{RunID: "Run-1", StepID: "run_agent", AttemptID: "Attempt-1", WorkDir: work})
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != core.StepSucceeded {
		t.Fatalf("status %s", got.Status)
	}
	argv := calls(t, log)
	if len(argv) != 5 {
		t.Fatalf("calls: %v", argv)
	}
	want := [][]string{{"ls", "-q"}, {"run", "claude", work, "--detach", "--name", "onrise-run-1-attempt-1", "--skills", "off"}, {"policy", "allow", "network", "api.anthropic.com", "--sandbox", "onrise-run-1-attempt-1"}, {"exec", "onrise-run-1-attempt-1", "claude", "-p", "--output-format", "stream-json", "--verbose"}, {"rm", "--force", "onrise-run-1-attempt-1"}}
	for i := range want {
		if strings.Join(argv[i], "|") != strings.Join(want[i], "|") {
			t.Errorf("call %d = %v, want %v", i, argv[i], want[i])
		}
	}
	if _, err := os.Stat(filepath.Join(work, "written-by-guest")); err != nil {
		t.Fatal(err)
	}
	before := len(argv)
	_, err = e.Run(context.Background(), core.StepInput{RunID: "run/1", AttemptID: "attempt-2", WorkDir: work})
	if err == nil {
		t.Fatal("accepted invalid ID")
	}
	if n := len(calls(t, log)); n != before {
		t.Fatalf("invalid ID called sbx %d times", n-before)
	}
}
