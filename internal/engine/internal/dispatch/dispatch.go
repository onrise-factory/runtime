// Package dispatch is nested under internal/engine, so the compiler
// restricts it to code rooted there. internal/engine/admission
// re-exports Verify as a read-only facade for other consumers.
package dispatch

import (
	"context"
	"strconv"
	"strings"
)

// key is unexported: nothing outside can present a matching key.
type key struct{}

// proof is unexported: callers can only read generation via Verify.
type proof struct {
	attemptID  string
	stepKind   string
	generation uint64
}

// Grant returns a context proving attemptID is dispatched, for a step
// of kind stepKind, at generation: the one kind authorized, never a
// specific index-prefixed id.
func Grant(ctx context.Context, attemptID, stepKind string, generation uint64) context.Context {
	return context.WithValue(ctx, key{}, proof{attemptID: attemptID, stepKind: stepKind, generation: generation})
}

// Verify reports the generation ctx's proof carries for attemptID and
// stepID, matching only stepID == stepKind, or stepID ==
// "<canonical non-negative decimal>/"+stepKind, the one shape
// compositeExecutor's real stage loop produces.
func Verify(ctx context.Context, attemptID, stepID string) (generation uint64, ok bool) {
	p, ok := ctx.Value(key{}).(proof)
	if !ok || p.attemptID != attemptID || p.generation == 0 {
		return 0, false
	}
	if stepID == p.stepKind {
		return p.generation, true
	}
	index, kind, found := strings.Cut(stepID, "/")
	if !found || kind != p.stepKind || !isCanonicalStageIndex(index) {
		return 0, false
	}
	return p.generation, true
}

// isCanonicalStageIndex reports whether s is exactly strconv.Itoa(i)
// for some i >= 0: no sign, leading zero, whitespace, or overflow.
func isCanonicalStageIndex(s string) bool {
	i, err := strconv.Atoi(s)
	return err == nil && i >= 0 && strconv.Itoa(i) == s
}
