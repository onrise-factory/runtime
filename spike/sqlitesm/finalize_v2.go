//go:build sqlitesm_finalize_v2

package sqlitesm

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"

	"github.com/onrise-factory/runtime/spike/harness"
)

// finalize_v2.go is v2's genuinely different post-approval step: unlike
// v1 (finalize_v1.go), which never looks at the worktree at all, v2
// reads the fakeagent's edit file and embeds its real, computed byte
// size in the comment body -- behaviour v1's code structurally cannot
// produce, so an upgrade test asserting on that computed value is
// asserting v2's body actually ran, not just that a label changed. Both
// tags are test-fixture-only: neither is ever passed by the default
// build, AC1's 50-iteration run, or ordinary `go test ./...`.
func finalize(env *harness.Env, run harness.RunSpec) error {
	db, err := openDB(env.Home)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()

	size, err := editedFileSize(env.WorktreeDir)
	if err != nil {
		return err
	}

	m := finalizeMarker(run)
	already, err := markerAlreadyPostedHTTP(env.GitHubAddr, m)
	if err != nil {
		return err
	}
	if !already {
		body := fmt.Sprintf("finalize v2: edited file is %d bytes <!-- onrise:%s -->", size, m)
		if err := postCommentHTTP(env.GitHubAddr, run.AttemptID+"-finalize", body); err != nil {
			return err
		}
	}
	if err := withImmediateTx(db, func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE attempts SET finalized_by = 'v2' WHERE attempt_id = ?`, run.AttemptID)
		return err
	}); err != nil {
		return err
	}
	return announce(env, testKillPointPostApprovalCommentPosted)
}

// testKillPointPostApprovalCommentPosted -- see finalize_v1.go's doc for
// why this is defined per-tagged-file rather than in engine.go.
const testKillPointPostApprovalCommentPosted = "X-test-post-approval-comment-posted"

// editedFileSize returns the byte size of the fakeagent's edit file
// (internal/testkit/fakeagent's agent-edit.txt) under worktree -- real
// computed state v1's code never reads.
func editedFileSize(worktree string) (int64, error) {
	info, err := os.Stat(filepath.Join(worktree, "agent-edit.txt"))
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}

// finalizeMarker returns the fixed, version-independent marker finalize
// posts -- see finalize_v1.go's doc for why it never varies by build.
func finalizeMarker(run harness.RunSpec) string {
	return fmt.Sprintf("fin:%s/%s/%s", run.RunID, run.Step, run.AttemptID)
}
