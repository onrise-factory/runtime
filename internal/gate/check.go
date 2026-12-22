package gate

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/onrise-factory/runtime/internal/csfs"
)

// RunCheck runs a mapped check inside worktree, retrying failed attempts as configured.
func (r *Runner) RunCheck(ctx context.Context, check csfs.Check, worktree string) (Result, error) {
	var result Result
	if check.RetriesMax < 0 || check.RetriesBackoffSeconds < 0 || check.TimeoutSeconds < 0 || len(check.Command) == 0 {
		return result, fmt.Errorf("gate: invalid check settings")
	}
	timeout, err := seconds(check.TimeoutSeconds)
	if err != nil {
		return result, err
	}
	backoff, err := seconds(check.RetriesBackoffSeconds)
	if err != nil {
		return result, err
	}
	command := Command{Argv: check.Command, IsString: check.CommandIsString}
	for i := 0; i <= check.RetriesMax; i++ {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		if i > 0 {
			if err := r.wait(ctx, backoff); err != nil {
				if ctx.Err() != nil {
					return result, ctx.Err()
				}
				return result, err
			}
			if err := ctx.Err(); err != nil {
				return result, err
			}
		}
		dir, err := checkDirectory(worktree, check.WorkingDirectory)
		if err != nil {
			return result, err
		}
		attempt, err := r.RunCommand(ctx, command, dir, timeout)
		if !attempt.StartTime.IsZero() {
			result.Attempts = append(result.Attempts, attempt)
		}
		if err != nil {
			return result, err
		}
		if attempt.ExitCode == 0 {
			result.Passed = true
			return result, nil
		}
	}
	return result, nil
}

func seconds(value int) (time.Duration, error) {
	if value < 0 {
		return 0, fmt.Errorf("gate: negative seconds")
	}
	if int64(value) > math.MaxInt64/int64(time.Second) {
		return 0, ErrDurationOverflow
	}
	return time.Duration(value) * time.Second, nil
}

func checkDirectory(worktree, working string) (string, error) {
	root, err := filepath.Abs(worktree)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrWorkingDirectory, err)
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrWorkingDirectory, err)
	}
	if filepath.IsAbs(working) {
		return "", fmt.Errorf("%w: absolute path", ErrWorkingDirectory)
	}
	target := filepath.Join(root, working)
	rel, err := filepath.Rel(root, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", fmt.Errorf("%w: path escapes worktree", ErrWorkingDirectory)
	}
	target, err = filepath.EvalSymlinks(target)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrWorkingDirectory, err)
	}
	rel, err = filepath.Rel(root, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", fmt.Errorf("%w: resolved path escapes worktree", ErrWorkingDirectory)
	}
	info, err := os.Stat(target)
	if err != nil || !info.IsDir() {
		return "", fmt.Errorf("%w: directory unavailable", ErrWorkingDirectory)
	}
	return target, nil
}
