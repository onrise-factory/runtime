package worktree

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
)

// MinGitVersion is the oldest git release this package supports: 2.11.0
// (2016-12-08), which introduced the explicit --porcelain=<version>
// selector git status --porcelain=v1 -z relies on (git-scm.com's
// git-status(1) docs for 2.11.4 are the first to document "Porcelain
// Format Version 2" alongside the version selector; git-worktree's own
// add/prune subcommands predate this, from Git 2.5/2.6). Every exported
// method checks the installed git against this before shelling out.
const MinGitVersion = "2.11.0"

var gitVersionPattern = regexp.MustCompile(`\d+\.\d+\.\d+`)

// runGit runs git -C dir args... and returns its combined output. dir
// and args are always package-internal values, never raw user input.
func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...) //nolint:gosec // dir and args are package-internal, never raw user input
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=onrise", "GIT_AUTHOR_EMAIL=onrise@localhost",
		"GIT_COMMITTER_NAME=onrise", "GIT_COMMITTER_EMAIL=onrise@localhost",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("worktree: git %v: %w: %s", args, err, out)
	}
	return string(out), nil
}

// parseGitVersion extracts the first \d+.\d+.\d+ match from output
// (covers "git version 2.39.2", "2.34.1.windows.1", and
// "2.39.2 (Apple Git-143)") and returns it as a three-component tuple.
func parseGitVersion(output string) ([3]int, error) {
	var v [3]int
	match := gitVersionPattern.FindString(output)
	if match == "" {
		return v, fmt.Errorf("worktree: could not parse a version number from %q", output)
	}
	parts := regexp.MustCompile(`\.`).Split(match, 3)
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			return v, fmt.Errorf("worktree: could not parse version component %q in %q: %w", p, output, err)
		}
		v[i] = n
	}
	return v, nil
}

// compareVersions returns -1, 0 or 1 as a is less than, equal to or
// greater than b, compared component-wise.
func compareVersions(a, b [3]int) int {
	for i := range a {
		switch {
		case a[i] < b[i]:
			return -1
		case a[i] > b[i]:
			return 1
		}
	}
	return 0
}

// ErrGitVersionTooOld is wrapped into the error every exported method
// returns when `git --version` parses below MinGitVersion.
var ErrGitVersionTooOld = errors.New("worktree: installed git is older than the minimum supported version")

// CheckGitVersion runs `git --version` (no -C, since there is no repo yet
// to scope it to) and compares it against MinGitVersion. It returns an
// error naming both versions when the installed git is too old. Exported
// so other packages (internal/doctor) can reuse this version gate instead
// of re-implementing it.
func CheckGitVersion(ctx context.Context) error {
	cmd := exec.CommandContext(ctx, "git", "--version") //nolint:gosec // fixed argument, not user input
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("worktree: git --version: %w: %s", err, out)
	}

	installed, err := parseGitVersion(string(out))
	if err != nil {
		return err
	}
	minVer, err := parseGitVersion(MinGitVersion)
	if err != nil {
		return err
	}

	if compareVersions(installed, minVer) < 0 {
		return fmt.Errorf("worktree: installed git %d.%d.%d is older than the minimum supported %s: %w",
			installed[0], installed[1], installed[2], MinGitVersion, ErrGitVersionTooOld)
	}
	return nil
}

// VersionAtLeast reports whether output (e.g. the combined output of
// `git --version`) names a version at or above min (e.g.
// MinGitVersion), reusing this package's own version parser and
// comparator rather than a second, independent one. Exported so a
// caller that must run `git --version` through its own exec call
// (internal/doctor, whose checks need process-group-safe timeout
// handling CheckGitVersion's own exec call does not have) can still
// decide the version gate without re-implementing the parser.
func VersionAtLeast(output, min string) (bool, error) {
	installed, err := parseGitVersion(output)
	if err != nil {
		return false, err
	}
	minVer, err := parseGitVersion(min)
	if err != nil {
		return false, err
	}
	return compareVersions(installed, minVer) >= 0, nil
}
