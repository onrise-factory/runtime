//go:build dbosstepremoved

package dbos

import (
	"os"
	"path/filepath"
)

// commentStepEnabled is v2-removed's behavior (AC4): the comment-post step
// present in v1 is removed entirely from this rebuild. runAttempt never
// calls dbos.RunAsStep for it, so on a replay recovering a v1 attempt that
// already checkpointed that step, nothing in this build ever tries to
// retrieve (and risks misattributing) that now-orphaned checkpoint --
// AC4's "clean" outcome (research.md's "Consequence" paragraph on step
// replay).
const commentStepEnabled = false

// agentStepExtra matches version_v2.go's: the point of this build is the
// removed step, not a different agent action.
func agentStepExtra(worktreeDir string) error {
	return os.WriteFile(filepath.Join(worktreeDir, "v2-extra.txt"), []byte("v2\n"), 0o600) //nolint:gosec // worktreeDir is a harness-controlled test worktree, never external input
}

// postApprovalExtra matches version_v2.go's: this build's point is the
// removed comment step, not a different post-approval action. Writes
// under homeDir (env.Home), not the worktree -- see version_v2.go's doc.
func postApprovalExtra(homeDir string) error {
	return os.WriteFile(filepath.Join(homeDir, "v2-post-approval.txt"), []byte("v2\n"), 0o600) //nolint:gosec // homeDir is a harness-controlled ONRISE_HOME-shaped directory, never external input
}
