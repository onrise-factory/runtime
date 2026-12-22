package gate

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/csfs"
	"github.com/onrise-factory/runtime/internal/procs"
)

func TestRunCheck_CommandFormFromYAML(t *testing.T) {
	for _, tc := range []struct {
		name, yamlCommand, wantOutput string
		passed, startError            bool
	}{
		{"string", "'printf shell > result'", "", true, false},
		{"argv", "[echo, 'one; echo two']", "one; echo two\n", true, false},
		{"single argv", "['echo one']", "", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			yaml := fmt.Sprintf(`csfsVersion: "0.1"
name: command-forms
repositories:
  - owner: acme
    name: repo
agentDefaults:
  model: claude-sonnet-4-6
pipeline:
  agent: lead
  start:
    to: run
  stages:
    run:
      agent: lead
      prompt: Run the check.
      checks:
        verify:
          command: %s
      to: end
`, tc.yamlCommand)
			if err := os.WriteFile(filepath.Join(root, "software-factory.yaml"), []byte(yaml), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(root, "agents", "lead"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "agents", "lead", "agent.md"), []byte("---\nrole: lead\n---\nRun checks.\n"), 0600); err != nil {
				t.Fatal(err)
			}
			factory, errs, unsupported, err := csfs.Load(root, t.TempDir())
			if err != nil || len(errs) != 0 || len(unsupported) != 0 {
				t.Fatalf("Load: err=%v errors=%v unsupported=%v", err, errs, unsupported)
			}
			check := factory.Pipeline.Stages[0].Checks[0]
			result, err := New().RunCheck(context.Background(), check, root)
			if err != nil || result.Passed != tc.passed || len(result.Attempts) != 1 {
				t.Fatalf("result=%+v err=%v", result, err)
			}
			attempt := result.Attempts[0]
			if attempt.Stdout != tc.wantOutput || (attempt.StartError != nil) != tc.startError {
				t.Fatalf("attempt=%+v", attempt)
			}
			if tc.name == "string" {
				data, err := os.ReadFile(filepath.Join(root, "result")) //nolint:gosec // result is inside the test-owned temporary directory
				if err != nil || string(data) != "shell" {
					t.Fatalf("result file=%q err=%v", data, err)
				}
			}
		})
	}
}

func TestRunCheck_TimeoutRetries(t *testing.T) {
	waits := 0
	runner := New(WithStopGrace(100*time.Millisecond), WithClock(nil, func(context.Context, time.Duration) error { waits++; return nil }))
	result, err := runner.RunCheck(context.Background(), csfs.Check{Command: []string{"sleep 30"}, CommandIsString: true, TimeoutSeconds: 1, RetriesMax: 1}, t.TempDir())
	if err != nil || result.Passed || len(result.Attempts) != 2 || waits != 1 {
		t.Fatalf("result=%+v err=%v waits=%d", result, err, waits)
	}
	for _, attempt := range result.Attempts {
		if !attempt.TimedOut || attempt.Cancelled || attempt.ExitCode != -1 {
			t.Fatalf("attempt=%+v", attempt)
		}
	}
}

func TestRunCommand_SignalDeath(t *testing.T) {
	attempt, err := New().RunCommand(context.Background(), Command{Argv: []string{"sh", "-c", "kill -TERM $$"}}, t.TempDir(), 0)
	if err != nil || attempt.ExitCode != -1 || attempt.TimedOut || attempt.Cancelled {
		t.Fatalf("attempt=%+v err=%v", attempt, err)
	}
}

func TestRunCommand_StopsRemainingGroup(t *testing.T) {
	dir := t.TempDir()
	attempt, err := New(WithStopGrace(100*time.Millisecond)).RunCommand(context.Background(), Command{Argv: []string{"sleep 30 & echo $! > child; exit 7"}, IsString: true}, dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "child")) //nolint:gosec // marker is inside the test-owned temporary directory
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	if attempt.ExitCode != 7 || attempt.TimedOut || attempt.Cancelled || procs.IsAlive(pid) {
		t.Fatalf("attempt=%+v childAlive=%t", attempt, procs.IsAlive(pid))
	}
}

func TestRunCheck_DurationOverflow(t *testing.T) {
	if strconv.IntSize < 64 {
		t.Skip("int cannot represent overflowing seconds")
	}
	value := int(math.MaxInt64/int64(time.Second) + 1)
	for _, tc := range []struct {
		name             string
		timeout, backoff int
	}{{"timeout", value, 0}, {"backoff", 0, value}} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			result, err := New().RunCheck(context.Background(), csfs.Check{Command: []string{"touch started"}, CommandIsString: true, TimeoutSeconds: tc.timeout, RetriesBackoffSeconds: tc.backoff}, dir)
			if !errors.Is(err, ErrDurationOverflow) || len(result.Attempts) != 0 {
				t.Fatalf("result=%+v err=%v", result, err)
			}
			if _, err := os.Stat(filepath.Join(dir, "started")); !os.IsNotExist(err) {
				t.Fatalf("command started: %v", err)
			}
		})
	}
}

func TestRunCommand_AlreadyCancelled(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	command := Command{Argv: []string{"touch started"}, IsString: true}
	attempt, err := New().RunCommand(ctx, command, dir, 0)
	if !errors.Is(err, context.Canceled) || !attempt.StartTime.IsZero() {
		t.Fatalf("attempt=%+v err=%v", attempt, err)
	}
	result, err := New().RunCheck(ctx, csfs.Check{Command: command.Argv, CommandIsString: true}, dir)
	if !errors.Is(err, context.Canceled) || len(result.Attempts) != 0 {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "started")); !os.IsNotExist(err) {
		t.Fatalf("command started: %v", err)
	}
}

func TestRunCommand_ExactOutputLimit(t *testing.T) {
	attempt, err := New().RunCommand(context.Background(), Command{Argv: []string{"sh", "-c", "head -c 10485760 /dev/zero; printf stderr >&2"}}, t.TempDir(), 0)
	if err != nil || attempt.ExitCode != 0 || len(attempt.Stdout) != OutputLimit || strings.Count(attempt.Stdout, "\x00") != OutputLimit || attempt.StdoutTruncated || attempt.Stderr != "stderr" || attempt.StderrTruncated {
		t.Fatalf("output lengths %d/%d flags %t/%t exit %d err %v", len(attempt.Stdout), len(attempt.Stderr), attempt.StdoutTruncated, attempt.StderrTruncated, attempt.ExitCode, err)
	}
}
