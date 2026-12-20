package main

import (
	"os"
	"path/filepath"
)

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
