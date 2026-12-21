package host_test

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
	"github.com/onrise-factory/runtime/internal/executor/host"
	"github.com/onrise-factory/runtime/internal/ownership"
	"github.com/onrise-factory/runtime/internal/procs"
)

func TestFencedRunPreservesCommandAndStreams(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	script := writeScript(t, fakeScript{Lines: []string{`{"type":"result","is_error":false}`}, Stderr: []string{"diagnostic"}})
	stdin := filepath.Join(t.TempDir(), "stdin")
	argv := filepath.Join(t.TempDir(), "argv")
	blobs := newFakeBlobStore()
	e := host.New(blobs, host.WithClaudePath(fakeClaudeBin), host.WithEnv(baseEnv("FAKECLAUDE_SCRIPT="+script, "FAKECLAUDE_STDIN_OUT="+stdin, "FAKECLAUDE_ARGV_OUT="+argv)), host.WithFencedLaunch(dir, ownership.Record{Attempt: "a", Generation: 1, Nonce: "n"}, func() *exec.Cmd { return exec.Command("/bin/true") }))
	input := core.StepInput{WorkDir: t.TempDir(), Prompt: "fenced prompt", RunID: "r", StepID: "s", AttemptID: "a"}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	result, err := e.Run(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != core.StepSucceeded {
		t.Fatalf("status: %s", result.Status)
	}
	got, err := os.ReadFile(stdin) //nolint:gosec // test-owned path under t.TempDir
	if err != nil || string(got) != input.Prompt {
		t.Fatalf("stdin: %q %v", got, err)
	}
	got, err = os.ReadFile(argv) //nolint:gosec // test-owned path under t.TempDir
	if err != nil || string(got) != "-p\n--output-format\nstream-json\n--verbose" {
		t.Fatalf("argv: %q %v", got, err)
	}
	if _, ok := blobs.get("runs/r/steps/s/attempts/a/stderr-tail.txt"); !ok {
		t.Fatal("missing stderr tail")
	}
}

func TestFencedRunProbeFailureDoesNotLaunchAgent(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "agent-started")
	e := host.New(newFakeBlobStore(), host.WithClaudePath(fakeClaudeBin), host.WithEnv(baseEnv("FAKECLAUDE_ARGV_OUT="+marker)), host.WithFencedLaunch(dir, ownership.Record{Attempt: "a", Generation: 1, Nonce: "n"}, func() *exec.Cmd { return exec.Command("/definitely/missing/probe") }))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := e.Run(ctx, core.StepInput{WorkDir: t.TempDir(), RunID: "r", StepID: "s", AttemptID: "a"})
	if !errors.Is(err, host.ErrFencedStartup) {
		t.Fatalf("startup error: %v", err)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("agent ran: %v", err)
	}
}

func TestFencedRunRejectedPermitNeverFallsBack(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "attempt")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "agent-started")
	e := host.New(newFakeBlobStore(), host.WithClaudePath(fakeClaudeBin), host.WithEnv(baseEnv("FAKECLAUDE_ARGV_OUT="+marker)), host.WithFencedLaunch(dir, ownership.Record{Attempt: "wrong-attempt", Generation: 1, Nonce: "n"}, func() *exec.Cmd { return exec.Command("/bin/true") }))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := e.Run(ctx, core.StepInput{WorkDir: t.TempDir(), RunID: "r", StepID: "s", AttemptID: "a"})
	if !errors.Is(err, host.ErrFencedStartup) {
		t.Fatalf("rejected permit: %v", err)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("agent ran: %v", err)
	}
}

func TestFencedRunCancelCleansSurvivingDescendant(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	blobs := newFakeBlobStore()
	e := host.New(blobs, host.WithClaudePath(fakeClaudeBin), host.WithEnv(baseEnv("FAKECLAUDE_SPAWN_CHILD=1", "FAKECLAUDE_SLEEP=30s")), host.WithFencedLaunch(dir, ownership.Record{Attempt: "a", Generation: 1, Nonce: "n"}, func() *exec.Cmd { return exec.Command("/bin/true") }))
	input := core.StepInput{WorkDir: t.TempDir(), RunID: "r", StepID: "s", AttemptID: "a"}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	var result core.StepResult
	var runErr error
	go func() { result, runErr = e.Run(ctx, input); close(done) }()
	key := "runs/r/steps/s/attempts/a/transcript.jsonl"
	var childPID int
	deadline := time.Now().Add(5 * time.Second)
	for childPID == 0 && time.Now().Before(deadline) {
		if b, ok := blobs.get(key); ok {
			for _, line := range strings.Split(string(b), "\n") {
				var event struct {
					Type string `json:"type"`
					PID  int    `json:"pid"`
				}
				if json.Unmarshal([]byte(line), &event) == nil && event.Type == "spawned_child" {
					childPID = event.PID
				}
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	if childPID == 0 {
		cancel()
		<-done
		t.Fatal("child did not start")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(6 * time.Second):
		t.Fatal("cancel did not complete")
	}
	if result.Status != core.StepCancelled || !errors.Is(runErr, context.Canceled) {
		t.Fatalf("cancel: %+v %v", result, runErr)
	}
	if procs.IsAlive(childPID) {
		t.Fatalf("descendant %d survived", childPID)
	}
	lock, err := ownership.Acquire(context.Background(), dir)
	if err != nil {
		t.Fatalf("lock remained held: %v", err)
	}
	_ = lock.Close()
}

func TestFencedRunWatchdogsAndDirectExit(t *testing.T) {
	for _, tc := range []struct {
		name    string
		lines   []string
		env     []string
		opts    []host.Option
		want    core.StepStatus
		wantErr bool
	}{
		{name: "direct exit", env: []string{"FAKECLAUDE_EXIT=7"}, want: core.StepFailed},
		{name: "timeout", env: []string{"FAKECLAUDE_SLEEP=30s"}, opts: []host.Option{host.WithTimeout(50 * time.Millisecond)}, want: core.StepTimeout},
		{name: "idle", env: []string{"FAKECLAUDE_SLEEP=30s"}, opts: []host.Option{host.WithIdleTimeout(50 * time.Millisecond)}, want: core.StepIdleTimeout},
		{name: "token", lines: []string{assistantLine(t, map[string]any{"input_tokens": 100})}, env: []string{"FAKECLAUDE_SLEEP=30s"}, opts: []host.Option{host.WithMaxTokensPerStep(1)}, want: core.StepTokenLimit},
		{name: "fatal", lines: []string{strings.Repeat("x", 100)}, env: []string{"FAKECLAUDE_SLEEP=30s"}, opts: []host.Option{host.WithMaxLineSize(32)}, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "a")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			script := writeScript(t, fakeScript{Lines: tc.lines})
			opts := append([]host.Option{host.WithClaudePath(fakeClaudeBin), host.WithEnv(baseEnv(append(tc.env, "FAKECLAUDE_SCRIPT="+script)...)), host.WithFencedLaunch(dir, ownership.Record{Attempt: "a", Generation: 1, Nonce: "n"}, func() *exec.Cmd { return exec.Command("/bin/true") })}, tc.opts...)
			e := host.New(newFakeBlobStore(), opts...)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			result, err := e.Run(ctx, core.StepInput{WorkDir: t.TempDir(), RunID: "r", StepID: "s", AttemptID: "a"})
			if tc.wantErr {
				if err == nil {
					t.Fatal("missing fatal error")
				}
				return
			}
			if err != nil || result.Status != tc.want {
				t.Fatalf("result: %+v %v; want %s", result, err, tc.want)
			}
			if tc.name == "direct exit" && result.ExitCode != 7 {
				t.Fatalf("exit code: %d, want 7", result.ExitCode)
			}
		})
	}
}
