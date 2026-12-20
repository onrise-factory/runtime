package github

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// errUnsafeRelPath is returned when a relPath given to CommitFile is
// not a safe, confined relative path: absolute, empty, or containing a
// "." or ".." segment.
var errUnsafeRelPath = errors.New("github: relPath is not a safe relative path")

// splitConfinedRelPath validates relPath and returns its slash-
// separated segments. It never allows an absolute path or a "." or
// ".." segment, so the segments can always be walked one directory at
// a time from worktreeDir without ever stepping outside it through the
// path string itself (a pre-existing symlink is a separate concern,
// handled by writeConfinedToWorktree's use of os.Root).
func splitConfinedRelPath(relPath string) ([]string, error) {
	if relPath == "" || filepath.IsAbs(relPath) {
		return nil, fmt.Errorf("%w: %q", errUnsafeRelPath, relPath)
	}
	segments := strings.Split(filepath.ToSlash(relPath), "/")
	for _, seg := range segments {
		if seg == "" || seg == "." || seg == ".." {
			return nil, fmt.Errorf("%w: %q", errUnsafeRelPath, relPath)
		}
	}
	return segments, nil
}

// openOrCreateConfinedDir resolves name as a subdirectory of root,
// refusing it outright if it already exists but is a symlink (whether
// or not that symlink's target would still resolve inside root),
// creating it at 0750 if it does not exist yet, and returns a new
// *os.Root confined to it. This mirrors internal/ledger's own Writer
// helper of the same name and purpose; duplicated here since neither
// package imports the other.
func openOrCreateConfinedDir(root *os.Root, name string) (*os.Root, error) {
	info, err := root.Lstat(name)
	switch {
	case err == nil:
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("github: %s is a symlink under %s, refusing to write through it", name, root.Name())
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("github: %s under %s is not a directory", name, root.Name())
		}
	case errors.Is(err, fs.ErrNotExist):
		if merr := root.Mkdir(name, 0o750); merr != nil && !errors.Is(merr, fs.ErrExist) {
			return nil, fmt.Errorf("github: create %s under %s: %w", name, root.Name(), merr)
		}
	default:
		return nil, fmt.Errorf("github: lstat %s under %s: %w", name, root.Name(), err)
	}

	sub, err := root.OpenRoot(name)
	if err != nil {
		return nil, fmt.Errorf("github: open %s under %s: %w", name, root.Name(), err)
	}
	return sub, nil
}

// writeConfinedToWorktree writes data to relPath inside a Root confined
// to worktreeDir, rejecting any symlinked directory or file component
// along the way — the same confinement internal/ledger's own Writer
// uses for its own evidence files — so a pre-existing symlink under any
// path component (for example evidence/<run> itself) can never redirect
// the write outside worktreeDir, even to a location that happens to
// still be inside it.
func writeConfinedToWorktree(worktreeDir, relPath string, data []byte) error {
	segments, err := splitConfinedRelPath(relPath)
	if err != nil {
		return err
	}

	root, err := os.OpenRoot(worktreeDir)
	if err != nil {
		return fmt.Errorf("github: open worktree %s: %w", worktreeDir, err)
	}
	defer func() { _ = root.Close() }()

	for _, dir := range segments[:len(segments)-1] {
		next, err := openOrCreateConfinedDir(root, dir)
		if err != nil {
			return err
		}
		if cerr := root.Close(); cerr != nil {
			_ = next.Close()
			return fmt.Errorf("github: close %s: %w", root.Name(), cerr)
		}
		root = next
	}

	name := segments[len(segments)-1]
	if info, lerr := root.Lstat(name); lerr == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("github: %s is a symlink under %s, refusing to write through it", name, root.Name())
		}
	} else if !errors.Is(lerr, fs.ErrNotExist) {
		return fmt.Errorf("github: lstat %s under %s: %w", name, root.Name(), lerr)
	}

	if werr := root.WriteFile(name, data, 0o644); werr != nil { //nolint:gosec // evidence/** is published on the pull request; it carries no secret and is meant to be world-readable once pushed
		return fmt.Errorf("github: write %s under %s: %w", name, root.Name(), werr)
	}
	return nil
}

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

// CommitFile writes data to relPath inside worktreeDir, confined
// against any pre-existing symlink in relPath's own directory
// components, stages only that path with "git add", and commits it
// with "git commit --only" — so the resulting commit contains exactly
// relPath, never whatever else happened to already be staged — with a
// message whose body is subject, followed by a blank line, followed by
// the literal trailer line "<trailerKey>: <trailerValue>" — built as a
// fixed string rather than via "git commit --trailer", since this
// single fixed trailer needs no general trailer-folding logic. It
// returns the new commit's SHA.
func CommitFile(worktreeDir, relPath string, data []byte, subject, trailerKey, trailerValue string) (sha string, err error) {
	if err := writeConfinedToWorktree(worktreeDir, relPath, data); err != nil {
		return "", err
	}

	addCmd := exec.Command("git", "-C", worktreeDir, "add", "--", relPath) //nolint:gosec // worktreeDir/relPath are caller-controlled values, never shell-interpreted
	if out, err := addCmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("github: git add %s in %s: %w: %s", relPath, worktreeDir, err, out)
	}

	message := subject + "\n\n" + trailerKey + ": " + trailerValue + "\n"
	commitCmd := exec.Command("git", "-C", worktreeDir, "commit", "--only", "-m", message, "--", relPath) //nolint:gosec // see above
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
