//go:build !sqlitesm_finalize_v1 && !sqlitesm_finalize_v2

package sqlitesm

import "github.com/onrise-factory/runtime/spike/harness"

// finalize is the production engine's post-approval step: a no-op --
// "the removed step" in the upgrade tests (upgrade_test.go), since this
// is the only version of finalize the default build, AC1's 50-iteration
// run, and ordinary `go test ./...` ever compile. Returning nil here
// still reaches runPostApprovalStep's own bookkeeping (finalize_ran=1,
// status='completed'): the step being absent is itself the recorded,
// terminal outcome, not silence.
//
// The two real, test-fixture-only implementations are finalize_v1.go and
// finalize_v2.go, compiled only with -tags=sqlitesm_finalize_v1 or
// -tags=sqlitesm_finalize_v2 respectively -- genuinely different
// function bodies, not this one parameterized by a build flag, so the
// upgrade tests prove a changed step body ran, not just a changed label.
func finalize(_ *harness.Env, _ harness.RunSpec) error { return nil }
