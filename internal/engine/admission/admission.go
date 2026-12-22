// Package admission is a dependency-light sibling of internal/engine:
// it imports neither the parent engine package nor DBOS, so a
// consumer like internal/executor/host can still verify internal/
// engine's own managed-dispatch proof without pulling DBOS in.
// Minting lives exclusively in the nested dispatch package; this one
// exposes only read-only verification.
package admission

import (
	"context"

	"github.com/onrise-factory/runtime/internal/engine/internal/dispatch"
)

// ManagedDispatchGeneration reports the generation ctx's dispatch
// proof carries for exactly attemptID and stepID, and whether one is present at all.
func ManagedDispatchGeneration(ctx context.Context, attemptID, stepID string) (generation uint64, ok bool) {
	return dispatch.Verify(ctx, attemptID, stepID)
}
