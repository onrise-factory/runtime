package gate

import (
	"context"
	"errors"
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

func TestRunCommand_ExitAndOutput(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		name           string
		command        Command
		exit           int
		stdout, stderr string
	}{
		{"string", Command{Argv: []string{"printf out; printf err >&2; exit 7"}, IsString: true}, 7, "out", "err"},
		{"argv", Command{Argv: []string{"sh", "-c", "printf direct"}}, 0, "direct", ""},
		{"missing", Command{Argv: []string{"missing-check-command-xyz"}}, -1, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := New().RunCommand(context.Background(), tc.command, dir, 0)
			if err != nil {
				t.Fatal(err)
			}
			if got.ExitCode != tc.exit || got.Stdout != tc.stdout || got.Stderr != tc.stderr {
				t.Fatalf("attempt = %+v", got)
			}
			if got.StartTime.IsZero() || got.DurationMillis < 0 {
				t.Fatalf("timing = %+v", got)
			}
			if tc.name == "missing" && got.StartError == nil {
				t.Fatal("missing start error")
			}
		})
	}
}

func TestRunCommand_FiltersTokens(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "secret")
	t.Setenv("GH_TOKEN", "secret")
	dir := t.TempDir()
	got, err := New().RunCommand(context.Background(), Command{Argv: []string{"sh", "-c", "env"}}, dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got.Stdout, "GITHUB_TOKEN=") || strings.Contains(got.Stdout, "GH_TOKEN=") {
		t.Fatalf("tokens present: %s", got.Stdout)
	}
	if !strings.Contains(got.Stdout, "PWD="+dir) {
		t.Fatalf("PWD missing: %s", got.Stdout)
	}
}

var _ = errors.Is
var _ = os.Stat
var _ = filepath.Join
var _ = time.Second
var _ = csfs.Check{}

func TestRunCommand_TimeoutStopsChild(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "child")
	command := Command{Argv: []string{"sleep 2 & echo $! > child; wait"}, IsString: true}
	got, err := New(WithStopGrace(100*time.Millisecond)).RunCommand(context.Background(), command, dir, 250*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	data, readErr := os.ReadFile(marker)
	if readErr != nil {
		t.Fatalf("child did not start: %v", readErr)
	}
	pid, convErr := strconv.Atoi(strings.TrimSpace(string(data)))
	if convErr != nil {
		t.Fatal(convErr)
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	if !got.TimedOut || got.ExitCode != -1 {
		t.Fatalf("attempt = %+v", got)
	}
	if procs.IsAlive(pid) {
		t.Fatalf("child %d still alive", pid)
	}
}

func TestRunCommand_OutputLimit(t *testing.T) {
	command := Command{Argv: []string{"sh", "-c", "head -c 10485761 /dev/zero; head -c 10485761 /dev/zero >&2; touch finished"}}
	dir := t.TempDir()
	got, err := New().RunCommand(context.Background(), command, dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got.ExitCode != 0 || len(got.Stdout) != OutputLimit || len(got.Stderr) != OutputLimit || !got.StdoutTruncated || !got.StderrTruncated {
		t.Fatalf("output lengths %d/%d flags %t/%t exit %d", len(got.Stdout), len(got.Stderr), got.StdoutTruncated, got.StderrTruncated, got.ExitCode)
	}
	if _, err := os.Stat(filepath.Join(dir, "finished")); err != nil {
		t.Fatal(err)
	}
}

func TestRunCheck_RetrySequence(t *testing.T) {
	now := time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, tc := range []struct {
		name, script                 string
		max, wantAttempts, wantWaits int
		passed                       bool
	}{
		{"pass", "exit 0", 2, 1, 0, true},
		{"second pass", "test -e attempted && exit 0; touch attempted; exit 1", 2, 2, 1, true},
		{"always fail", "exit 3", 2, 3, 2, false},
		{"missing", "missing-check-command-xyz", 1, 2, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			waits := 0
			runner := New(WithClock(func() time.Time { return now }, func(ctx context.Context, d time.Duration) error {
				waits++
				if d != 3*time.Second {
					t.Errorf("wait = %v", d)
				}
				return nil
			}))
			check := csfs.Check{Command: []string{tc.script}, CommandIsString: tc.name != "missing", RetriesMax: tc.max, RetriesBackoffSeconds: 3}
			got, err := runner.RunCheck(context.Background(), check, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if got.Passed != tc.passed || len(got.Attempts) != tc.wantAttempts || waits != tc.wantWaits {
				t.Fatalf("result = %+v, waits=%d", got, waits)
			}
			for _, attempt := range got.Attempts {
				if !attempt.StartTime.Equal(now) || attempt.Command.Argv[0] != tc.script {
					t.Fatalf("attempt = %+v", attempt)
				}
			}
		})
	}
}

func TestRunCheck_WorkingDirectory(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "nested"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, working, want string }{{"root", "", root}, {"nested", "nested", filepath.Join(root, "nested")}} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := New().RunCheck(context.Background(), csfs.Check{Command: []string{"pwd"}, WorkingDirectory: tc.working}, root)
			if err != nil {
				t.Fatal(err)
			}
			if !got.Passed || strings.TrimSpace(got.Attempts[0].Stdout) != tc.want {
				t.Fatalf("result = %+v", got)
			}
		})
	}
}

func TestRunCheck_RejectWorkingDirectory(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"../outside", outside, "link", "missing"} {
		t.Run(path, func(t *testing.T) {
			marker := filepath.Join(root, "started")
			got, err := New().RunCheck(context.Background(), csfs.Check{Command: []string{"touch started"}, CommandIsString: true, WorkingDirectory: path}, root)
			if !errors.Is(err, ErrWorkingDirectory) || len(got.Attempts) != 0 {
				t.Fatalf("result=%+v, err=%v", got, err)
			}
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Fatalf("command started: %v", err)
			}
		})
	}
}

func TestRunCheck_CancelDuringBackoff(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	runner := New(WithClock(nil, func(context.Context, time.Duration) error { cancel(); return nil }))
	got, err := runner.RunCheck(ctx, csfs.Check{Command: []string{"exit 1"}, CommandIsString: true, RetriesMax: 2}, t.TempDir())
	if !errors.Is(err, context.Canceled) || len(got.Attempts) != 1 || got.Passed {
		t.Fatalf("result=%+v err=%v", got, err)
	}
}
