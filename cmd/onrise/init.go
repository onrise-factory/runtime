package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

var (
	sshOriginRe   = regexp.MustCompile(`^git@github\.com:([^/]+)/(.+?)(\.git)?$`)
	httpsOriginRe = regexp.MustCompile(`^https://github\.com/([^/]+)/(.+?)(\.git)?$`)
	githubNameRe  = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
)

// repoFromOrigin reads root's git "origin" remote and, when it is a
// GitHub URL in SSH or HTTPS form with an owner and name made only of
// GitHub's allowed path-segment characters, returns that owner and
// name. Any other case (no git binary, no origin remote, a non-GitHub
// host, or characters outside [A-Za-z0-9._-]) returns ok == false: a
// crafted remote URL can never inject anything beyond those characters
// into the rendered software-factory.yaml.
func repoFromOrigin(root string) (owner, name string, ok bool) {
	cmd := exec.Command("git", "-C", root, "remote", "get-url", "origin") //nolint:gosec // root is an absolute path already resolved by findGitRoot, not external input
	out, err := cmd.Output()
	if err != nil {
		return "", "", false
	}

	url := strings.TrimSpace(string(out))

	match := sshOriginRe.FindStringSubmatch(url)
	if match == nil {
		match = httpsOriginRe.FindStringSubmatch(url)
	}
	if match == nil {
		return "", "", false
	}

	owner, name = match[1], match[2]
	if !githubNameRe.MatchString(owner) || !githubNameRe.MatchString(name) {
		return "", "", false
	}
	return owner, name, true
}

// findGitRoot walks up from start looking for a .git entry (a directory
// in a normal checkout, or a file in a worktree), the same way
// csfs.FindRoot walks up for software-factory.yaml. It returns
// ("", false, nil) when it reaches the filesystem root without finding
// one, never an error for that case: the caller turns that into the
// exit-2 "not inside a git repository" message.
func findGitRoot(start string) (string, bool, error) {
	abs, err := filepath.Abs(start)
	if err != nil {
		return "", false, err
	}

	dir := abs
	for {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return dir, true, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", false, nil
		}
		dir = parent
	}
}
