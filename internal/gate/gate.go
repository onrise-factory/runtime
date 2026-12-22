package gate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/onrise-factory/runtime/internal/procs"
)

const OutputLimit = 10 * 1024 * 1024

var ErrWorkingDirectory = errors.New("gate: invalid working directory")
var ErrDurationOverflow = errors.New("gate: duration overflow")

type Command struct {
	Argv     []string
	IsString bool
}
type Attempt struct {
	Command         Command
	ExitCode        int
	TimedOut        bool
	Cancelled       bool
	StartTime       time.Time
	DurationMillis  int64
	Stdout          string
	Stderr          string
	StdoutTruncated bool
	StderrTruncated bool
	StartError      error
}
type Result struct {
	Attempts []Attempt
	Passed   bool
}
type Option func(*Runner)
type Runner struct {
	now       func() time.Time
	wait      func(context.Context, time.Duration) error
	stopGrace time.Duration
}

func New(opts ...Option) *Runner {
	r := &Runner{now: time.Now, wait: func(ctx context.Context, d time.Duration) error {
		timer := time.NewTimer(d)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return nil
		}
	}, stopGrace: 10 * time.Second}
	for _, opt := range opts {
		opt(r)
	}
	return r
}
func WithClock(now func() time.Time, wait func(context.Context, time.Duration) error) Option {
	return func(r *Runner) {
		if now != nil {
			r.now = now
		}
		if wait != nil {
			r.wait = wait
		}
	}
}
func WithStopGrace(d time.Duration) Option {
	return func(r *Runner) {
		if d > 0 {
			r.stopGrace = d
		}
	}
}

func (r *Runner) RunCommand(ctx context.Context, command Command, dir string, timeout time.Duration) (Attempt, error) {
	if len(command.Argv) == 0 || timeout < 0 {
		return Attempt{}, fmt.Errorf("gate: invalid command or timeout")
	}
	if err := ctx.Err(); err != nil {
		return Attempt{}, err
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return Attempt{}, fmt.Errorf("%w: %s", ErrWorkingDirectory, dir)
	}
	start := time.Now()
	attempt := Attempt{Command: command, ExitCode: -1, StartTime: r.now().UTC()}
	args := command.Argv
	if command.IsString {
		args = []string{"sh", "-c", args[0]}
	}
	cmd := exec.Command(args[0], args[1:]...) //nolint:gosec // command is the requested check
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader("")
	cmd.Env = commandEnv(dir)
	cmd.WaitDelay = time.Second
	var stdout, stderr cappedOutput
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	finish := func() {
		attempt.DurationMillis = max(0, time.Since(start).Milliseconds())
		attempt.Stdout, attempt.StdoutTruncated = stdout.result()
		attempt.Stderr, attempt.StderrTruncated = stderr.result()
	}
	if err = ctx.Err(); err != nil {
		return Attempt{}, err
	}
	handle, err := procs.Start(cmd)
	if err != nil {
		attempt.StartError = err
		finish()
		return attempt, nil
	}
	observedCtx := ctx
	cancel := func() {}
	if timeout > 0 {
		observedCtx, cancel = context.WithTimeout(ctx, timeout)
	}
	_, observeErr := procs.ObserveChildExit(observedCtx, handle.Identity().PID, handle.Identity().StartTime)
	callerErr := ctx.Err()
	timedOut := callerErr == nil && observedCtx.Err() == context.DeadlineExceeded
	cancel()
	stopCtx, stopCancel := context.WithTimeout(context.Background(), r.stopGrace+5*time.Second)
	stopErr := handle.Stop(stopCtx, procs.StopOptions{Grace: r.stopGrace})
	stopCancel()
	if errors.Is(stopErr, exec.ErrWaitDelay) {
		stopErr = nil
	}
	if cmd.ProcessState != nil {
		attempt.ExitCode = cmd.ProcessState.ExitCode()
	}
	if callerErr != nil {
		attempt.Cancelled = true
		attempt.ExitCode = -1
	} else if timedOut {
		attempt.TimedOut = true
		attempt.ExitCode = -1
	}
	finish()
	if callerErr != nil {
		return attempt, errors.Join(callerErr, stopErr)
	}
	if timedOut {
		return attempt, stopErr
	}
	return attempt, errors.Join(observeErr, stopErr)
}
func commandEnv(dir string) []string {
	env := make([]string, 0, len(os.Environ())+1)
	for _, v := range os.Environ() {
		if strings.HasPrefix(v, "GITHUB_TOKEN=") || strings.HasPrefix(v, "GH_TOKEN=") || strings.HasPrefix(v, "PWD=") {
			continue
		}
		env = append(env, v)
	}
	return append(env, "PWD="+dir)
}

type cappedOutput struct {
	mu        sync.Mutex
	data      bytes.Buffer
	truncated bool
}

func (w *cappedOutput) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := len(p)
	available := OutputLimit - w.data.Len()
	if available < n {
		w.truncated = true
		p = p[:max(0, available)]
	}
	_, _ = w.data.Write(p)
	return n, nil
}

func (w *cappedOutput) result() (string, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.data.String(), w.truncated
}
