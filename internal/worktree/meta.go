package worktree

import (
	"fmt"
	"os"
	"path/filepath"
)

// metaDirName is the subdirectory of <root>/worktrees holding each run's
// recorded base-commit sidecar file, kept outside any worktree directory
// an agent sees (keeps D6/D8's "nothing of ours in the worktree"
// property for metadata too).
const metaDirName = ".meta"

func metaPath(worktreesDir, runID string) string {
	return filepath.Join(worktreesDir, metaDirName, runID+".base")
}

// readRecordedBase reads the base commit recorded for runID under
// worktreesDir, if any. The second return value is false if no metadata
// file exists yet (a fresh run).
func readRecordedBase(worktreesDir, runID string) (string, bool, error) {
	data, err := os.ReadFile(metaPath(worktreesDir, runID))
	if err != nil {
		if os.IsNotExist(err) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("worktree: read recorded base for %s: %w", runID, err)
	}
	return string(data), true, nil
}

// writeRecordedBase writes commit as the base recorded for runID under
// worktreesDir, mode 0600, creating the .meta directory at 0700 if
// needed.
func writeRecordedBase(worktreesDir, runID, commit string) error {
	metaDir := filepath.Join(worktreesDir, metaDirName)
	if err := os.MkdirAll(metaDir, 0o700); err != nil {
		return fmt.Errorf("worktree: create %s: %w", metaDir, err)
	}
	if err := os.WriteFile(metaPath(worktreesDir, runID), []byte(commit), 0o600); err != nil {
		return fmt.Errorf("worktree: write recorded base for %s: %w", runID, err)
	}
	return nil
}

// removeRecordedBase deletes runID's recorded-base metadata file, if
// any. A missing file is not an error.
func removeRecordedBase(worktreesDir, runID string) error {
	if err := os.Remove(metaPath(worktreesDir, runID)); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("worktree: remove recorded base for %s: %w", runID, err)
	}
	return nil
}
