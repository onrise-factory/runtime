package sbx

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/store/sqlite"
)

func fake(t *testing.T) (log, envLog string) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "sbx")
	out, err := exec.Command("go", "build", "-o", bin, "./testdata/fakesbx").CombinedOutput() //nolint:gosec // fixed test fixture build, as in srt_test.go
	if err != nil {
		t.Fatalf("build fake: %v: %s", err, out)
	}
	t.Setenv("PATH", dir)
	log = filepath.Join(dir, "calls.jsonl")
	t.Setenv("FAKE_SBX_LOG", log)
	envLog = filepath.Join(dir, "envs.jsonl")
	t.Setenv("FAKE_SBX_ENV_LOG", envLog)
	return log, envLog
}

// envSummary mirrors testdata/fakesbx's own type: the only environment
// information it logs, never the raw environment.
type envSummary struct {
	SSHAuthSockPresent bool `json:"ssh_auth_sock_present"`
	MarkerPresent      bool `json:"marker_present"`
}

func envCalls(t *testing.T, path string) []envSummary {
	t.Helper()
	data, err := os.ReadFile(path) //nolint:gosec // test-owned call log under t.TempDir()
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var result []envSummary
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var summary envSummary
		if err := json.Unmarshal([]byte(line), &summary); err != nil {
			t.Fatal(err)
		}
		result = append(result, summary)
	}
	return result
}

func TestNoSSHAuthSockForwarded(t *testing.T) {
	log, envLog := fake(t)
	t.Setenv("SSH_AUTH_SOCK", "/tmp/leak.sock")
	t.Setenv("ONRISE_TEST_MARKER", "present")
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
		if err := tx.CreateRun(ctx, core.Run{ID: "run-noagent", Factory: "test", CreatedAt: time.Now()}); err != nil {
			return err
		}
		return tx.RecordAttemptIntent(ctx, "run-noagent", core.Attempt{ID: "attempt-noagent", StartedAt: time.Now()})
	}); err != nil {
		t.Fatal(err)
	}
	e, err := New(nil, store, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Run(ctx, core.StepInput{RunID: "run-noagent", StepID: "run_agent", AttemptID: "attempt-noagent", WorkDir: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	envs := envCalls(t, envLog)
	if len(envs) == 0 {
		t.Fatal("no invocations logged")
	}
	for i, summary := range envs {
		if summary.SSHAuthSockPresent {
			t.Fatalf("invocation %d forwarded SSH_AUTH_SOCK", i)
		}
		if !summary.MarkerPresent {
			t.Fatalf("invocation %d missing marker variable", i)
		}
	}
	for _, args := range calls(t, log) {
		if len(args) > 0 && args[0] == "settings" {
			t.Fatalf("called sbx settings: %v", args)
		}
	}
}

func TestCancelTimeoutAndSweep(t *testing.T) {
	for _, tc := range []struct {
		name    string
		timeout bool
	}{{"cancel", false}, {"timeout", true}} {
		t.Run(tc.name, func(t *testing.T) {
			log, _ := fake(t)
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
			runCtx := ctx
			if tc.timeout {
				e.SetStepTimeout(100 * time.Millisecond)
			} else {
				var cancel context.CancelFunc
				runCtx, cancel = context.WithCancel(ctx)
				defer cancel()
				cancelAfterCall(t, runCtx, log, agentExecStarted, cancel)
			}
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
		log, _ := fake(t)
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

// readCalls reads the fake sbx call log like calls, but without a *testing.T,
// so a goroutine other than the test's own may poll it.
func readCalls(path string) [][]string {
	data, err := os.ReadFile(path) //nolint:gosec // test-owned call log under t.TempDir()
	if err != nil {
		return nil
	}
	var result [][]string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var args []string
		if json.Unmarshal([]byte(line), &args) == nil {
			result = append(result, args)
		}
	}
	return result
}

// agentExecStarted reports whether args is the agent's own exec call
// (distinct from an earlier check's own "exec ... sh" probe).
func agentExecStarted(args []string) bool {
	return len(args) > 2 && args[0] == "exec" && args[2] != "sh"
}

// cancelAfterCall cancels runCtx once the fake sbx log records a call
// matching want, so a slow setup under load can never make a fixed-delay
// cancel land before, instead of during, the call it is meant to
// interrupt. Its polling goroutine stops as soon as runCtx is done for any
// other reason, or otherwise after 25s (inside this package's own 30s
// cleanup bound, so a never-matched want still lets the test's own
// assertions fail it instead of hanging); a registered t.Cleanup cancels
// and waits for that goroutine to exit before t.TempDir is removed.
func cancelAfterCall(t *testing.T, runCtx context.Context, log string, want func(args []string) bool, cancel context.CancelFunc) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		deadline := time.Now().Add(25 * time.Second)
		for time.Now().Before(deadline) {
			select {
			case <-runCtx.Done():
				return
			default:
			}
			for _, args := range readCalls(log) {
				if want(args) {
					cancel()
					return
				}
			}
			time.Sleep(2 * time.Millisecond)
		}
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			t.Error("cancelAfterCall: poller did not exit")
		}
	})
}

func TestRunSandboxLifecycle(t *testing.T) {
	log, _ := fake(t)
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
	if len(argv) != 8 {
		t.Fatalf("calls: %v", argv)
	}
	want := [][]string{
		{"ls", "-q"},
		{"run", "claude", work, "--detach", "--name", "onrise-run-1-attempt-1", "--skills", "off"},
		nil, /* the agent check, asserted below */
		{"secret", "ls", "--sandbox", "onrise-run-1-attempt-1", "--json"},
		{"secret", "ls", "--global", "--json"},
		{"policy", "allow", "network", "api.anthropic.com", "--sandbox", "onrise-run-1-attempt-1"},
		{"exec", "onrise-run-1-attempt-1", "env", "-u", "GH_TOKEN", "-u", "GITHUB_TOKEN", "claude", "-p", "--output-format", "stream-json", "--verbose"},
		{"rm", "--force", "onrise-run-1-attempt-1"},
	}
	for i := range want {
		if want[i] == nil {
			continue
		}
		if strings.Join(argv[i], "|") != strings.Join(want[i], "|") {
			t.Errorf("call %d = %v, want %v", i, argv[i], want[i])
		}
	}
	check := argv[2]
	if len(check) != 5 || check[0] != "exec" || check[1] != "onrise-run-1-attempt-1" || check[2] != "sh" || check[3] != "-c" {
		t.Errorf("agent check call = %v", check)
	}
	for _, i := range []int{3, 4} {
		if strings.Contains(strings.Join(argv[i], " "), "--service") {
			t.Errorf("secret ls call %d used --service: %v", i, argv[i])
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

// findAgentCall returns the first logged "exec" call containing an
// exact token match for agent, or nil; scoped to "exec" so the "run
// claude/codex ..." sandbox-creation call is never mistaken for it.
func findAgentCall(argv [][]string, agent string) []string {
	for _, args := range argv {
		if len(args) == 0 || args[0] != "exec" {
			continue
		}
		for _, a := range args[1:] {
			if a == agent {
				return args
			}
		}
	}
	return nil
}

// wantEnvPrefix is the "env -u GH_TOKEN -u GITHUB_TOKEN" prefix every
// agent-launch call must carry immediately before the agent binary.
var wantEnvPrefix = []string{"env", "-u", "GH_TOKEN", "-u", "GITHUB_TOKEN"}

// assertPrefixBeforeToken fails unless call contains an exact match for
// token with prefix immediately before it.
func assertPrefixBeforeToken(t *testing.T, call []string, token string, prefix []string) {
	t.Helper()
	idx := -1
	for i, a := range call {
		if a == token {
			idx = i
			break
		}
	}
	if idx < len(prefix) || strings.Join(call[idx-len(prefix):idx], "|") != strings.Join(prefix, "|") {
		t.Fatalf("call = %v, want %v immediately before %q", call, prefix, token)
	}
}

func TestAgentStartDropsGitHubTokens(t *testing.T) {
	t.Run("claude", func(t *testing.T) {
		log, _ := fake(t)
		e := newExecutor(t, "run-nogh-claude", "attempt-claude")
		if _, err := e.Run(context.Background(), core.StepInput{RunID: "run-nogh-claude", StepID: "run_agent", AttemptID: "attempt-claude", WorkDir: t.TempDir()}); err != nil {
			t.Fatal(err)
		}
		call := findAgentCall(calls(t, log), "claude")
		if call == nil {
			t.Fatal("no logged call started claude")
		}
		assertPrefixBeforeToken(t, call, "claude", wantEnvPrefix)
	})

	t.Run("codex", func(t *testing.T) {
		log, _ := fake(t)
		t.Setenv("CODEX_HOME", "/guest/codex")
		e := newExecutor(t, "run-nogh-codex", "attempt-codex")
		input := core.StepInput{RunID: "run-nogh-codex", StepID: "run_agent", AttemptID: "attempt-codex", WorkDir: t.TempDir(), Args: []string{"codex"}}
		if _, err := e.Run(context.Background(), input); err != nil {
			t.Fatal(err)
		}
		call := findAgentCall(calls(t, log), "codex")
		if call == nil {
			t.Fatal("no logged call started codex")
		}
		if len(call) < 3 || call[1] != "-e" || call[2] != "CODEX_HOME=/guest/codex" {
			t.Fatalf("codex call = %v, want -e CODEX_HOME=/guest/codex at indices 1-2", call)
		}
		assertPrefixBeforeToken(t, call, "codex", wantEnvPrefix)
	})
}

// TestFakeSbxRejectsExecFlagAfterSandboxName locks in the fixture's own
// flag-position rule, against the built fake binary directly.
func TestFakeSbxRejectsExecFlagAfterSandboxName(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "sbx")
	out, err := exec.Command("go", "build", "-o", bin, "./testdata/fakesbx").CombinedOutput() //nolint:gosec // fixed test fixture build
	if err != nil {
		t.Fatalf("build fake: %v: %s", err, out)
	}
	run := func(args ...string) int {
		cmd := exec.Command(bin, args...) //nolint:gosec // fixed test fixture binary
		cmd.Env = append(os.Environ(), "FAKE_SBX_LOG="+filepath.Join(dir, "calls.jsonl"))
		if err := cmd.Run(); err != nil {
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) {
				return exitErr.ExitCode()
			}
			t.Fatalf("run fake sbx: %v", err)
		}
		return 0
	}
	if code := run("exec", "onrise-test", "-e", "CODEX_HOME=x", "codex", "exec", "--json", "-C", "/tmp"); code != 127 {
		t.Fatalf("flag after name: exit %d, want 127", code)
	}
	if code := run("exec", "-e", "CODEX_HOME=x", "onrise-test", "codex", "exec", "--json", "-C", "/tmp"); code != 0 {
		t.Fatalf("flag before name: exit %d, want 0", code)
	}
}
