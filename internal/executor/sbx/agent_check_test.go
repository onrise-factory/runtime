package sbx

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/store/sqlite"
)

func newAttemptStore(t *testing.T, runID, attemptID string) core.Store {
	t.Helper()
	store, err := sqlite.Open(context.Background(), sqlite.WithRoot(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	ctx := context.Background()
	if err := store.WithTx(ctx, func(tx core.StoreTx) error {
		if err := tx.CreateRun(ctx, core.Run{ID: runID, Factory: "test", CreatedAt: time.Now()}); err != nil {
			return err
		}
		return tx.RecordAttemptIntent(ctx, runID, core.Attempt{ID: core.AttemptID(attemptID), StartedAt: time.Now()})
	}); err != nil {
		t.Fatal(err)
	}
	return store
}

func agentCallStarted(argv [][]string) bool {
	for _, args := range argv {
		if len(args) == 0 || args[0] != "exec" {
			continue
		}
		for _, a := range args[1:] {
			if a == "claude" || a == "codex" {
				return true
			}
		}
	}
	return false
}

func TestRunStopsOnReachableOrUnclearAgent(t *testing.T) {
	for _, tc := range []struct {
		name        string
		check       string
		wantUnclear bool
	}{
		{name: "reachable", check: "reachable", wantUnclear: false},
		{name: "unclear", check: "unclear", wantUnclear: true},
		{name: "fail", check: "fail", wantUnclear: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log, _ := fake(t)
			t.Setenv("FAKE_SBX_SSH_CHECK", tc.check)
			store := newAttemptStore(t, "run-"+tc.name, "attempt-"+tc.name)
			e, err := New(nil, store, nil)
			if err != nil {
				t.Fatal(err)
			}
			_, err = e.Run(context.Background(), core.StepInput{RunID: "run-" + tc.name, StepID: "run_agent", AttemptID: "attempt-" + tc.name, WorkDir: t.TempDir()})
			var sshErr *SSHAgentError
			if !errors.As(err, &sshErr) {
				t.Fatalf("error = %v, want *SSHAgentError", err)
			}
			if sshErr.Unclear != tc.wantUnclear {
				t.Fatalf("Unclear = %v, want %v", sshErr.Unclear, tc.wantUnclear)
			}
			if !errors.Is(err, ErrSSHAgentForwarded) {
				t.Fatalf("not ErrSSHAgentForwarded: %v", err)
			}
			var exitCoder interface{ ExitCode() int }
			if !errors.As(err, &exitCoder) || exitCoder.ExitCode() != 2 {
				t.Fatalf("exit code: %v", err)
			}
			if !strings.Contains(err.Error(), "SSH agent") || !strings.Contains(err.Error(), "ssh.agentSocketPath") {
				t.Fatalf("message missing required text: %v", err)
			}
			if tc.wantUnclear {
				if !strings.Contains(err.Error(), "did not return a clear answer") {
					t.Fatalf("unclear message = %v", err)
				}
			} else if !strings.Contains(err.Error(), "an SSH agent answered") {
				t.Fatalf("reachable message = %v", err)
			}
			if strings.Contains(err.Error(), "fake-socket-path") {
				t.Fatalf("leaked check output: %v", err)
			}
			argv := calls(t, log)
			if agentCallStarted(argv) {
				t.Fatalf("agent started: %v", argv)
			}
			last := argv[len(argv)-1]
			if len(last) < 2 || last[0] != "rm" || last[1] != "--force" {
				t.Fatalf("no cleanup: %v", argv)
			}
		})
	}
}

func TestCancelDuringAgentCheck(t *testing.T) {
	log, _ := fake(t)
	t.Setenv("FAKE_SBX_SSH_CHECK", "hang")
	store := newAttemptStore(t, "run-hang", "attempt-hang")
	e, err := New(nil, store, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	time.AfterFunc(200*time.Millisecond, cancel)
	start := time.Now()
	result, err := e.Run(ctx, core.StepInput{RunID: "run-hang", StepID: "run_agent", AttemptID: "attempt-hang", WorkDir: t.TempDir()})
	if time.Since(start) > 30*time.Second {
		t.Fatal("cleanup exceeded 30s")
	}
	if !errors.Is(err, context.Canceled) || result.Status != core.StepCancelled {
		t.Fatalf("cancel = %v, %v", result, err)
	}
	argv := calls(t, log)
	if agentCallStarted(argv) {
		t.Fatalf("agent started: %v", argv)
	}
	last := argv[len(argv)-1]
	if len(last) < 2 || last[0] != "rm" || last[1] != "--force" {
		t.Fatalf("no cleanup: %v", argv)
	}
}

// TestAgentCheckScript runs agentCheckScript directly in a local sh whose
// PATH holds only the programs the script needs, so the host's own socat
// can never be found; only a fake socat (and the real rm/timeout/sleep/
// printf the script or its fakes need) sits on PATH.
func TestAgentCheckScript(t *testing.T) {
	shPath, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh not available")
	}
	need := map[string]string{}
	for _, name := range []string{"rm", "timeout", "sleep", "printf"} {
		path, err := exec.LookPath(name)
		if err != nil {
			t.Skipf("%s not available", name)
		}
		need[name] = path
	}

	script := strings.ReplaceAll(agentCheckScript, "/run/ssh-agent.sock", filepath.Join(t.TempDir(), "no-such-agent.sock"))

	writeFakeSocat := func(t *testing.T, dir, body string) {
		t.Helper()
		path := filepath.Join(dir, "socat")
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil { //nolint:gosec // test fixture under t.TempDir()
			t.Fatal(err)
		}
	}

	for _, tc := range []struct {
		name      string
		socatBody string
		omitSocat bool
		want      string
		slow      bool
	}{
		{name: "no reply", socatBody: "exit 0", want: "NONE"},
		{name: "reply", socatBody: "printf '\\000\\000\\000\\005\\014\\000\\000\\000\\000'\nexit 0", want: "REACHABLE"},
		{name: "non-zero exit", socatBody: "exit 5", want: "UNCLEAR"},
		{name: "exit 124", socatBody: "sleep 10", want: "UNCLEAR", slow: true},
		{name: "socat missing", omitSocat: true, want: "UNCLEAR"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.slow && testing.Short() {
				t.Skip("short mode: skipping real 5s timeout wait")
			}
			dir := t.TempDir()
			for name, path := range need {
				if err := os.Symlink(path, filepath.Join(dir, name)); err != nil {
					t.Fatal(err)
				}
			}
			if !tc.omitSocat {
				writeFakeSocat(t, dir, tc.socatBody)
			}
			t.Setenv("PATH", dir)
			t.Setenv("SSH_AUTH_SOCK", "")
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, shPath, "-c", script) //nolint:gosec // fixed test script, isolated PATH
			out, err := cmd.Output()
			if err != nil {
				if _, ok := err.(*exec.ExitError); !ok {
					t.Fatalf("run script: %v", err)
				}
			}
			got := strings.TrimSpace(string(out))
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// TestAgentCheckScriptProbesDistinctSockets exercises the script with two
// distinct UNIX sockets live at once: one standing in for /run/ssh-agent.sock
// and a different one standing in for $SSH_AUTH_SOCK. A fake socat answers
// differently per socket address so each path's contribution is isolated.
func TestAgentCheckScriptProbesDistinctSockets(t *testing.T) {
	shPath, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh not available")
	}
	need := map[string]string{}
	for _, name := range []string{"rm", "timeout"} {
		path, err := exec.LookPath(name)
		if err != nil {
			t.Skipf("%s not available", name)
		}
		need[name] = path
	}

	for _, tc := range []struct {
		name       string
		secondBody string
		want       string
	}{
		{name: "second socket replies", secondBody: "printf '\\000\\000\\000\\005\\014\\000\\000\\000\\000'\nexit 0", want: "REACHABLE"},
		{name: "second socket fails", secondBody: "exit 7", want: "UNCLEAR"},
		{name: "both sockets clean", secondBody: "exit 0", want: "NONE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// A short directory, not t.TempDir(), which nests the test name
			// into the path and can exceed the roughly 104-byte UNIX socket
			// path limit on macOS.
			sockDir, err := os.MkdirTemp("", "sbxssh")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(sockDir) })

			sock1Path := filepath.Join(sockDir, "first.sock")
			l1, err := net.Listen("unix", sock1Path)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = l1.Close() }()

			sock2Path := filepath.Join(sockDir, "second.sock")
			l2, err := net.Listen("unix", sock2Path)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = l2.Close() }()

			script := strings.ReplaceAll(agentCheckScript, "/run/ssh-agent.sock", sock1Path)

			dir := t.TempDir()
			for name, path := range need {
				if err := os.Symlink(path, filepath.Join(dir, name)); err != nil {
					t.Fatal(err)
				}
			}
			socatScript := fmt.Sprintf("#!/bin/sh\naddr=\"$4\"\ncase \"$addr\" in\n  TCP:gateway.docker.internal:3129)\n    exit 0\n    ;;\n  UNIX-CONNECT:%s)\n    exit 0\n    ;;\n  UNIX-CONNECT:%s)\n    %s\n    ;;\n  *)\n    exit 1\n    ;;\nesac\n", sock1Path, sock2Path, tc.secondBody)
			if err := os.WriteFile(filepath.Join(dir, "socat"), []byte(socatScript), 0o700); err != nil { //nolint:gosec // test fixture under t.TempDir()
				t.Fatal(err)
			}

			t.Setenv("PATH", dir)
			t.Setenv("SSH_AUTH_SOCK", sock2Path)

			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, shPath, "-c", script) //nolint:gosec // fixed test script, isolated PATH
			out, err := cmd.Output()
			if err != nil {
				if _, ok := err.(*exec.ExitError); !ok {
					t.Fatalf("run script: %v", err)
				}
			}
			got := strings.TrimSpace(string(out))
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}
