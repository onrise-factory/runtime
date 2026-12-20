// Package doctor implements the environment checks behind `onrise doctor`:
// a read-only report on whether the tools and directories a factory run
// needs are present, new enough and usable.
package doctor

import (
	"bytes"
	"context"
	"os/exec"
	"strings"
	"time"
)

// Level is the severity of one Check.
type Level string

const (
	OK   Level = "OK"
	WARN Level = "WARN"
	FAIL Level = "FAIL"
)

// Check is the result of one diagnostic: its level, and a detail that
// carries a fix hint whenever Level is not OK.
type Check struct {
	Name   string `json:"name"`
	Level  Level  `json:"level"`
	Detail string `json:"detail"`
}

// Report is the full result of a Run: every Check plus the process exit
// code they imply together.
type Report struct {
	Checks []Check `json:"checks"`
	Exit   int     `json:"exit"`
}

// cmdTimeout bounds every subprocess a check starts, so one hung tool
// cannot block the whole report.
const cmdTimeout = 3 * time.Second

// runVersion runs name with args (typically "--version") under
// cmdTimeout and returns its trimmed combined output, for display only.
func runVersion(ctx context.Context, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, cmdTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // name/args are package-internal literals, never external input
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// runProbe runs name with args (typically a status/login subcommand)
// under cmdTimeout and reports only whether it exited zero. Its output
// is discarded, never captured into anything a Check can expose: this
// is the structural guarantee that a status command's stdout/stderr
// (which may carry a token) can never reach a Check's Detail or the
// JSON report.
func runProbe(ctx context.Context, name string, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, cmdTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // name/args are package-internal literals, never external input
	cmd.Stdout = &bytes.Buffer{}
	cmd.Stderr = &bytes.Buffer{}
	return cmd.Run()
}
