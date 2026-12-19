//go:build !sqlitesm_finalize

package sqlitesm

import "github.com/onrise-factory/runtime/spike/harness"

// finalize is the production engine's post-approval step: a no-op. The
// real, test-fixture-only implementation lives in finalize_fixture.go,
// compiled only with -tags=sqlitesm_finalize -- never part of the default
// build, AC1's 50-iteration run, or ordinary `go test ./...`.
func finalize(_ *harness.Env, _ harness.RunSpec) error { return nil }
