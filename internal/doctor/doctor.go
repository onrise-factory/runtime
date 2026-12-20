// Package doctor implements the environment checks behind `onrise doctor`:
// a read-only report on whether the tools and directories a factory run
// needs are present, new enough and usable.
package doctor

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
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

// cmdKillGrace bounds how long Wait may spend closing a timed-out
// command's output pipes after killProcessGroup has run, in case some
// process outside the killed group still holds a pipe end open.
const cmdKillGrace = 2 * time.Second

// prepareCmd puts cmd in its own process group and arms it so a
// context timeout kills that whole group, not just cmd's own process:
// a wrapper CLI (e.g. a node/npm shim) commonly forks a child that
// would otherwise keep the output pipe open past the timeout, as
// Process.Kill alone (exec.CommandContext's default Cancel) cannot
// reach a forked child, only an exec'd replacement of cmd itself.
// WaitDelay is a backstop: Wait returns at most this long after
// Cancel runs even if closing the pipes takes longer.
func prepareCmd(cmd *exec.Cmd) {
	setProcessGroup(cmd)
	cmd.Cancel = func() error { return killProcessGroup(cmd) }
	cmd.WaitDelay = cmdKillGrace
}

// maxVersionDetailLen caps a sanitized version string's length, so an
// unexpectedly long line cannot inflate a Check's Detail.
const maxVersionDetailLen = 80

// sanitizeVersionOutput reduces raw version-command output to a
// single line safe to put in a Check's Detail: the first non-empty
// line, trimmed, with control characters stripped and length capped.
// A CLI that prints several lines (banners, release notes, a
// multi-line "logged in as ..." notice) must not split one check
// across several report lines, and a line past the first could echo
// something sensitive; callers that put version output into a Detail
// always sanitize it first.
func sanitizeVersionOutput(output string) string {
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var b strings.Builder
		for _, r := range line {
			if r >= 0x20 && r != 0x7f {
				b.WriteRune(r)
			}
		}
		line = b.String()
		if len(line) > maxVersionDetailLen {
			line = line[:maxVersionDetailLen]
		}
		return line
	}
	return ""
}

// runVersion runs name with args (typically "--version") under
// cmdTimeout and returns its trimmed combined output, for display only.
func runVersion(ctx context.Context, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, cmdTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // name/args are package-internal literals, never external input
	prepareCmd(cmd)
	out, err := cmd.CombinedOutput()
	cleanupProcessGroup(cmd)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// cleanupProcessGroup runs after a command has returned from Wait or
// CombinedOutput, for any reason, and kills whatever remains of its
// process group. cmd.Cancel only runs when ctx itself is done; a
// wrapper that exits well inside cmdTimeout after forking a
// grandchild never cancels its context, yet that grandchild can still
// be holding the output pipe open when WaitDelay gives up on it. This
// unconditional cleanup is what actually ends that grandchild in that
// case — cmd.Cancel's own call to the same kill only covers the
// still-running-past-the-deadline case.
func cleanupProcessGroup(cmd *exec.Cmd) {
	_ = killProcessGroup(cmd)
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
	prepareCmd(cmd)
	cmd.Stdout = &bytes.Buffer{}
	cmd.Stderr = &bytes.Buffer{}
	err := cmd.Run()
	cleanupProcessGroup(cmd)
	return err
}

// resolveHome returns the ONRISE_HOME directory to inspect: the
// ONRISE_HOME environment variable if set and non-empty, otherwise
// "~/.onrise". It is read-only: it never creates or checks for the
// directory's existence.
func resolveHome() string {
	if home := os.Getenv("ONRISE_HOME"); home != "" {
		return home
	}
	dir, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, ".onrise")
}

// Run performs every check and returns the assembled Report. The six
// checks that shell out run concurrently, each owning one slot of a
// pre-sized slice, so the worst case is one cmdTimeout window rather
// than the sum of all six; onrise_home and server do only local
// filesystem stats, so they run inline afterward.
func Run(ctx context.Context) Report {
	home := resolveHome()

	jobs := []struct {
		name string
		fn   func(context.Context) Check
	}{
		{"git", checkGit},
		{"github", checkGitHub},
		{"claude", func(ctx context.Context) Check { return checkAgentCLI(ctx, claudeCLI) }},
		{"codex", func(ctx context.Context) Check { return checkAgentCLI(ctx, codexCLI) }},
		{"srt", checkSRT},
		{"sbx", func(ctx context.Context) Check { return checkAgentCLI(ctx, sbxCLI) }},
	}

	checks := make([]Check, len(jobs)+2)
	var wg sync.WaitGroup
	for i, j := range jobs {
		wg.Add(1)
		go func(i int, fn func(context.Context) Check) {
			defer wg.Done()
			checks[i] = fn(ctx)
		}(i, j.fn)
	}
	wg.Wait()

	checks[len(jobs)] = checkOnriseHome(home)
	checks[len(jobs)+1] = checkServer(home)

	return Report{Checks: checks, Exit: computeExit(checks)}
}

// computeExit returns 0 when git, github and at least one of
// claude/codex are OK, 1 otherwise. Every other check (srt, sbx,
// server, and onrise_home's own level) never affects this result.
func computeExit(checks []Check) int {
	ok := map[string]bool{}
	for _, c := range checks {
		ok[c.Name] = c.Level == OK
	}
	if ok["git"] && ok["github"] && (ok["claude"] || ok["codex"]) {
		return 0
	}
	return 1
}
