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
