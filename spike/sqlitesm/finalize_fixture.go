//go:build sqlitesm_finalize

package sqlitesm

import (
	"database/sql"
	"fmt"

	"github.com/onrise-factory/runtime/spike/harness"
)

// stepLabel identifies which build's finalize code ran; overridable at
// link time via -ldflags -X .../spike/sqlitesm.stepLabel=<value>, so the
// upgrade tests (engine_test.go) can tell which rebuilt binary's code
// executed the finalize step after a restart. This file is test-fixture
// plumbing only, compiled exclusively with -tags=sqlitesm_finalize --
// never part of the default build, AC1's 50-iteration run, or ordinary
// `go test ./...`.
var stepLabel = "v1"

// finalizeMarker returns the fixed, version-independent marker finalize
// posts -- the SQLite analogue of P0-06's pinned ApplicationVersion
// (design.md "Upgrade tests"): it never includes stepLabel, so a dedup
// check reading it is still testing "does the rebuilt engine avoid
// posting twice for one attempt," not merely "do two different markers
// look different." What is allowed to vary by build is the comment body
// text surrounding this fixed marker, and finalized_by.
func finalizeMarker(run harness.RunSpec) string {
	return fmt.Sprintf("fin:%s/%s/%s", run.RunID, run.Step, run.AttemptID)
}

// finalize is the real, test-fixture-only post-approval step: it posts a
// comment whose body states stepLabel (the varying, build-specific part)
// behind the pinned marker above, and records in attempts.finalized_by
// which build's stepLabel actually ran it.
func finalize(env *harness.Env, run harness.RunSpec) error {
	db, err := openDB(env.Home)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()

	body := fmt.Sprintf("finalize ran under stepLabel=%q <!-- onrise:%s -->", stepLabel, finalizeMarker(run))
	if err := postCommentHTTP(env.GitHubAddr, run.AttemptID+"-finalize", body); err != nil {
		return err
	}

	return withImmediateTx(db, func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE attempts SET finalized_by = ? WHERE attempt_id = ?`, stepLabel, run.AttemptID)
		return err
	})
}
