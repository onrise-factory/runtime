//go:build sqlitesm_finalize_v1

package sqlitesm

import (
	"database/sql"
	"fmt"

	"github.com/onrise-factory/runtime/spike/harness"
)

// finalize_v1.go and finalize_v2.go are two genuinely different,
// build-tag-gated post-approval step implementations -- not one function
// parameterized by a linker-set string -- so the upgrade tests
// (upgrade_test.go) can assert on behaviour only one version's compiled
// body actually produces, not merely a different label. Both are
// test-fixture-only: neither tag is ever passed by the default build,
// AC1's 50-iteration run, or ordinary `go test ./...`.
//
// v1's body is fixed and content-independent: it never reads anything
// from the worktree, unlike v2 (see finalize_v2.go).
func finalize(env *harness.Env, run harness.RunSpec) error {
	db, err := openDB(env.Home)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()

	m := finalizeMarker(run)
	already, err := markerAlreadyPostedHTTP(env.GitHubAddr, m)
	if err != nil {
		return err
	}
	if !already {
		body := fmt.Sprintf("finalize v1: fixed summary, no worktree inspection <!-- onrise:%s -->", m)
		if err := postCommentHTTP(env.GitHubAddr, run.AttemptID+"-finalize", body); err != nil {
			return err
		}
	}
	if err := withImmediateTx(db, func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE attempts SET finalized_by = 'v1' WHERE attempt_id = ?`, run.AttemptID)
		return err
	}); err != nil {
		return err
	}
	return announce(env, testKillPointPostApprovalCommentPosted)
}

// testKillPointPostApprovalCommentPosted is not one of the harness's
// public K1-K7 kill points -- spike/harness's killPointOrder and
// spike/cmd/recovery's validKillPoints never include it, so the
// 50-iteration sweep never selects it and it never appears in committed
// results. Defined here (and identically in finalize_v2.go, same
// per-file duplication finalizeMarker already uses) rather than in
// engine.go specifically so the announce call is reachable only from a
// build-tagged file: engine.go's runPostApprovalStep runs on every
// build, including the default one and the public K1-K7 sweep, and must
// never announce this. It exists only so upgrade_test.go can SIGKILL a
// real child process in the narrow window between finalize's own
// successful work (posting its comment, recording finalized_by) and
// runPostApprovalStep committing finalize_ran -- exercising the crash
// this reconciliation rule exists for without adding a new point to the
// harness's own public contract.
const testKillPointPostApprovalCommentPosted = "X-test-post-approval-comment-posted"

// finalizeMarker returns the fixed, version-independent marker finalize
// posts -- the SQLite analogue of P0-06's pinned ApplicationVersion
// (design.md "Upgrade tests"): it never varies between v1 and v2, so a
// dedup check reading it is still testing "does the rebuilt engine avoid
// posting twice for one attempt," not merely "do two different markers
// look different." What is allowed to vary by build is the comment body
// text surrounding this fixed marker, and finalized_by.
func finalizeMarker(run harness.RunSpec) string {
	return fmt.Sprintf("fin:%s/%s/%s", run.RunID, run.Step, run.AttemptID)
}
