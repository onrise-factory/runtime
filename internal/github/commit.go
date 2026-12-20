package github

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// gitTrailerSeparator is a byte that cannot appear in a C string (and so
// cannot be passed through argv as part of git's --format argument,
// ruling out NUL), used to split "git log"'s own "%H<sep>%B" format
// output: a commit message may contain this byte too, but %H's 40 hex
// digits never do, so splitting on its first occurrence always lands
// exactly between the SHA and the message body.
const gitTrailerSeparator = "\x01"

// HeadTrailerCommit reports whether worktreeDir's current HEAD commit
// carries a trailer line "<trailerKey>: <trailerValue>" in the trailer
// block (the final blank-line-separated paragraph) of its commit
// message — parsed the same way "git interpret-trailers --parse" would
// read a single fixed-key trailer. found is false, with a nil error, on
// an empty repository (no commits yet) or when HEAD has no such
// trailer.
func HeadTrailerCommit(worktreeDir, trailerKey, trailerValue string) (sha string, found bool, err error) {
	cmd := exec.Command("git", "-C", worktreeDir, "log", "-1", "--format=%H"+gitTrailerSeparator+"%B", "HEAD") //nolint:gosec // worktreeDir/trailerKey/trailerValue are caller-controlled values, never shell-interpreted
	out, runErr := cmd.CombinedOutput()
	if runErr != nil {
		if strings.Contains(string(out), "does not have any commits yet") || strings.Contains(string(out), "unknown revision") {
			return "", false, nil
		}
		return "", false, fmt.Errorf("github: git log HEAD in %s: %w: %s", worktreeDir, runErr, out)
	}

	parts := strings.SplitN(string(out), gitTrailerSeparator, 2)
	if len(parts) != 2 {
		return "", false, fmt.Errorf("github: unexpected git log output in %s: %q", worktreeDir, out)
	}
	headSHA := strings.TrimSpace(parts[0])
	if !hasTrailer(parts[1], trailerKey, trailerValue) {
		return "", false, nil
	}
	return headSHA, true, nil
}

// hasTrailer reports whether body's trailer block — its final
// blank-line-separated paragraph — contains a line exactly equal to
// "<key>: <value>" once surrounding whitespace is trimmed.
func hasTrailer(body, key, value string) bool {
	trimmed := strings.TrimRight(body, "\n")
	paragraphs := strings.Split(trimmed, "\n\n")
	last := paragraphs[len(paragraphs)-1]
	want := key + ": " + value
	for _, line := range strings.Split(last, "\n") {
		if strings.TrimSpace(line) == want {
			return true
		}
	}
	return false
}

// CommitFile writes data to relPath inside worktreeDir, stages it with
// "git add", and commits it with a message whose body is subject,
// followed by a blank line, followed by the literal trailer line
// "<trailerKey>: <trailerValue>" — built as a fixed string rather than
// via "git commit --trailer", since this single fixed trailer needs no
// general trailer-folding logic. It returns the new commit's SHA.
func CommitFile(worktreeDir, relPath string, data []byte, subject, trailerKey, trailerValue string) (sha string, err error) {
	fullPath := filepath.Join(worktreeDir, relPath)
	if err := os.MkdirAll(filepath.Dir(fullPath), 0o750); err != nil {
		return "", fmt.Errorf("github: mkdir %s: %w", filepath.Dir(fullPath), err)
	}
	if err := os.WriteFile(fullPath, data, 0o644); err != nil { //nolint:gosec // evidence/** is published on the pull request; it carries no secret and is meant to be world-readable once pushed
		return "", fmt.Errorf("github: write %s: %w", fullPath, err)
	}

	addCmd := exec.Command("git", "-C", worktreeDir, "add", "--", relPath) //nolint:gosec // worktreeDir/relPath are caller-controlled values, never shell-interpreted
	if out, err := addCmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("github: git add %s in %s: %w: %s", relPath, worktreeDir, err, out)
	}

	message := subject + "\n\n" + trailerKey + ": " + trailerValue + "\n"
	commitCmd := exec.Command("git", "-C", worktreeDir, "commit", "-m", message) //nolint:gosec // see above
	if out, err := commitCmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("github: git commit in %s: %w: %s", worktreeDir, err, out)
	}

	revCmd := exec.Command("git", "-C", worktreeDir, "rev-parse", "HEAD") //nolint:gosec // worktreeDir is a caller-controlled value, never shell-interpreted
	out, err := revCmd.Output()
	if err != nil {
		return "", fmt.Errorf("github: git rev-parse HEAD in %s: %w", worktreeDir, err)
	}
	return strings.TrimSpace(string(out)), nil
}

// RemoteBranchHead returns the SHA "origin" currently reports for
// refs/heads/branch, read via "git ls-remote" — never git's own local
// knowledge of a remote-tracking ref, which could be stale. It returns
// "" if the remote has no such branch yet. This is a read only: its
// result is never used directly as a --force-with-lease value (see
// internal/ledger.Publish, which compares it against two SHAs it
// already knows before deciding whether and how to push).
func RemoteBranchHead(ctx context.Context, worktreeDir, branch string) (sha string, err error) {
	cmd := exec.CommandContext(ctx, "git", "-C", worktreeDir, "ls-remote", "origin", "refs/heads/"+branch) //nolint:gosec // worktreeDir/branch are caller-controlled values, never shell-interpreted
	out, runErr := cmd.CombinedOutput()
	if runErr != nil {
		return "", fmt.Errorf("github: git ls-remote origin refs/heads/%s in %s: %w: %s", branch, worktreeDir, runErr, out)
	}

	line := strings.TrimSpace(string(out))
	if line == "" {
		return "", nil
	}
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return "", nil
	}
	return fields[0], nil
}
