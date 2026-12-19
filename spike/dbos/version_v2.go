//go:build dbosstepv2 && !dbosstepremoved

package dbos

import (
	"os"
	"path/filepath"
)

// commentStepEnabled is v2's behavior (AC3): still post the result
// comment, same as v1.
const commentStepEnabled = true

// agentStepExtra is v2's agent-step body: the same edit as v1, plus one
// extra, harmless file touch -- different enough from v1's literal source
// that DBOS's default hash-of-source ApplicationVersion genuinely differs
// between the two builds (owner decision 2a's "default version"
// observation needs that difference to be real, not cosmetic).
func agentStepExtra(worktreeDir string) error {
	return os.WriteFile(filepath.Join(worktreeDir, "v2-extra.txt"), []byte("v2\n"), 0o600) //nolint:gosec // worktreeDir is a harness-controlled test worktree, never external input
}

// postApprovalExtra is v2's post-approval step body (review finding,
// AC3): the one place in this build's workflow where version-differentiated
// code runs strictly after Recv returns, so a test observing this file can
// tell which version's code actually ran the post-approval step, as
// opposed to agentStepExtra's marker, which only shows which version's
// *pre*-approval checkpoint got reused on replay. Writes under homeDir
// (env.Home), never the worktree (review fix, round 2: a worktree write
// here was never committed, leaving it dirty relative to the recorded
// commit Resume's rule 3 promises -- see engine.go's postApprovalStep).
func postApprovalExtra(homeDir string) error {
	return os.WriteFile(filepath.Join(homeDir, "v2-post-approval.txt"), []byte("v2\n"), 0o600) //nolint:gosec // homeDir is a harness-controlled ONRISE_HOME-shaped directory, never external input
}
