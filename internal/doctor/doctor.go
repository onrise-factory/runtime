// Package doctor implements the environment checks behind `onrise doctor`:
// a read-only report on whether the tools and directories a factory run
// needs are present, new enough and usable.
package doctor

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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

// versionTokenPattern matches a version number such as "2.39.2" or
// "1.2.3-beta.1", never anything else in a command's output.
var versionTokenPattern = regexp.MustCompile(`\d+(?:\.\d+)+(?:-[A-Za-z0-9.]+)?`)

// unknownVersion is what a Check reports in place of a version number
// when none could be found, so a path with nothing to extract still
// never puts any raw command output into a Detail.
const unknownVersion = "version unknown"

// extractVersionToken returns only the first version-number-shaped
// token in output (e.g. "2.39.2" out of "git version 2.39.2 (Apple
// Git-143)"), never any other byte of it: a CLI's banner, release
// notes, a login notice, or anything else past the version number
// itself must never reach a Check's Detail or the error text built
// around one. Every path that puts a command's version into a Detail
// goes through this, not the raw output.
func extractVersionToken(output string) string {
	if m := versionTokenPattern.FindString(output); m != "" {
		return m
	}
	return unknownVersion
}

// runVersion runs name with args (typically "--version") under
// cmdTimeout and returns its trimmed combined output, for display only.
func runVersion(ctx context.Context, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, cmdTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // name/args are package-internal literals, never external input
	prepareCmd(cmd)
	out, err := cmd.CombinedOutput()
	killIfGroupStillAlive(cmd, err)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// killIfGroupStillAlive signals cmd's process group only while a
// member of it is known to still be alive, never after Wait has
// returned cleanly. cmd.Cancel already covers the one case where the
// deadline fires before Wait reaps the leader. The other live case is
// exec.ErrWaitDelay: Wait returns it only when the leader has exited
// but WaitDelay still had to give up waiting for some process to
// close the output pipe, meaning a group member is alive and its
// pgid is still reserved. Once a clean Wait has reaped every member,
// the pgid is free for the kernel to hand to an unrelated process
// group, so signaling it then (as an earlier, now-removed
// unconditional cleanup here did) could kill something this check
// never started.
func killIfGroupStillAlive(cmd *exec.Cmd, err error) {
	if errors.Is(err, exec.ErrWaitDelay) {
		_ = killProcessGroup(cmd)
	}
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
	killIfGroupStillAlive(cmd, err)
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
