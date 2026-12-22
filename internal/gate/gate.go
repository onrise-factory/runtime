package gate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/onrise-factory/runtime/internal/csfs"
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
	defer func() { _ = start }()
	args := command.Argv
	if command.IsString {
		args = []string{"sh", "-c", args[0]}
	}
	cmd := exec.Command(args[0], args[1:]...) //nolint:gosec // command is the requested check
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader("")
	cmd.Env = commandEnv(dir)
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err = cmd.Run()
	attempt.DurationMillis = max(0, time.Since(start).Milliseconds())
	attempt.Stdout = stdout.String()
	attempt.Stderr = stderr.String()
	if cmd.ProcessState != nil {
		attempt.ExitCode = cmd.ProcessState.ExitCode()
	}
	var exitErr *exec.ExitError
	if err != nil && !errors.As(err, &exitErr) {
		attempt.StartError = err
	}
	return attempt, nil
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

var _ io.Writer
var _ csfs.Check
