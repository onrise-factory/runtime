// Package grant re-exports internal/pipeline/internal/mint's Grant type
// and its read-only Verify check, for callers outside internal/pipeline
// -- internal/executor/host is the first one -- that must accept and
// check a grant but must never mint one. Mint is deliberately not
// re-exported here.
package grant

import "github.com/onrise-factory/runtime/internal/pipeline/internal/mint"

// Grant is engine-authorized evidence that exactly one invocation may
// launch: a run, attempt and canonical step tied to a generation. See
// internal/pipeline/internal/mint.Grant.
type Grant = mint.Grant

// Verify reports whether g authorizes exactly run, attempt and step,
// given actualGeneration -- a value the caller must have read
// independently (ownership.ReadGeneration), never trusted from g alone.
func Verify(g Grant, run, attempt, step string, actualGeneration uint64) error {
	return g.Verify(run, attempt, step, actualGeneration)
}
