package doctor

import (
	"context"
	"fmt"
	"regexp"
	"strconv"

	"github.com/onrise-factory/runtime/internal/worktree"
)

var gitVersionPattern = regexp.MustCompile(`\d+\.\d+\.\d+`)

// parseGitVersionOutput extracts the first \d+.\d+.\d+ match from
// output (e.g. "git version 2.39.2") as a three-component tuple. This
// package cannot call worktree.CheckGitVersion for the live gating
// decision (see checkGit) without a second, unprotected exec call, and
// this fix's scope does not add a further worktree export beyond the
// CheckGitVersion rename already made, so the tiny parser is
// duplicated here instead.
func parseGitVersionOutput(output string) ([3]int, error) {
	var v [3]int
	match := gitVersionPattern.FindString(output)
	if match == "" {
		return v, fmt.Errorf("could not parse a version number from %q", output)
	}
	parts := regexp.MustCompile(`\.`).Split(match, 3)
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			return v, fmt.Errorf("could not parse version component %q in %q: %w", p, output, err)
		}
		v[i] = n
	}
	return v, nil
}

// compareVersionTuples returns -1, 0 or 1 as a is less than, equal to
// or greater than b, compared component-wise.
func compareVersionTuples(a, b [3]int) int {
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

// checkGit reports whether git is installed and at or above
// worktree.MinGitVersion. The version check runs once, through this
// package's own process-group-protected exec seam (runVersion): a git
// wrapper that forks a child (e.g. a shim script) is then killed as a
// whole on timeout, which a second, separate exec call (such as
// worktree.CheckGitVersion's own) would not be.
func checkGit(ctx context.Context) Check {
	version, err := runVersion(ctx, "git", "--version")
	if err != nil {
		return Check{"git", FAIL, "git not found or did not respond: " + err.Error() + "; fix: install git " + worktree.MinGitVersion + " or newer"}
	}

	installed, err := parseGitVersionOutput(version)
	if err != nil {
		return Check{"git", FAIL, err.Error() + "; fix: install git " + worktree.MinGitVersion + " or newer"}
	}
	minVer, err := parseGitVersionOutput(worktree.MinGitVersion)
	if err != nil {
		return Check{"git", FAIL, err.Error()}
	}
	if compareVersionTuples(installed, minVer) < 0 {
		return Check{"git", FAIL, fmt.Sprintf("installed git %d.%d.%d is older than the minimum supported %s", installed[0], installed[1], installed[2], worktree.MinGitVersion) + "; fix: upgrade git to " + worktree.MinGitVersion + " or newer"}
	}

	return Check{"git", OK, version + " (minimum " + worktree.MinGitVersion + ")"}
}
