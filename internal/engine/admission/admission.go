// Package admission is a dependency-light sibling of internal/engine,
// not internal/engine itself: it imports neither the parent engine
// package nor DBOS. It exists so a consumer like internal/executor/host,
// which cannot import internal/engine at all (that would pull DBOS
// into its own closure), can still verify internal/engine's own
// managed-dispatch proof. It imports internal/engine/internal/dispatch,
// nested under internal/engine so Go's own internal-import rule
// restricts it to code rooted there -- this package included, since
// it lives under internal/engine/ -- but not internal/executor/host,
// internal/pipeline, or anything else outside that tree. Minting
// lives exclusively in the nested package; this one exposes only
// read-only verification.
package admission

import (
	"context"

	"github.com/onrise-factory/runtime/internal/engine/internal/dispatch"
)

// ManagedDispatchGeneration reports the generation ctx's dispatch
// proof carries for exactly attemptID and stepID, and whether a
// genuine one -- minted only by internal/engine's own trusted
// dispatch -- is present at all.
func ManagedDispatchGeneration(ctx context.Context, attemptID, stepID string) (generation uint64, ok bool) {
	return dispatch.Verify(ctx, attemptID, stepID)
}
