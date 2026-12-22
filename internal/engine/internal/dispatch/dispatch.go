// Package dispatch is nested under internal/engine, so Go's own
// internal-import rule restricts it to code rooted there, enforced
// by the compiler. internal/engine/admission re-exports Verify as a
// read-only facade for consumers, like internal/executor/host, that
// cannot import this package or internal/engine at all.
package dispatch

import (
	"context"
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
// of kind stepKind, at generation. Engine dispatches once per attempt,
// not once per real step, so stepKind is the one kind this grant
// authorizes (e.g. "run_agent"), never a specific index-prefixed id.
func Grant(ctx context.Context, attemptID, stepKind string, generation uint64) context.Context {
	return context.WithValue(ctx, key{}, proof{attemptID: attemptID, stepKind: stepKind, generation: generation})
}

// Verify reports the generation ctx's proof carries for attemptID and
// stepID, matching when stepID equals stepKind verbatim or ends in
// "/"+stepKind (e.g. "0/run_agent" for stepKind "run_agent").
func Verify(ctx context.Context, attemptID, stepID string) (generation uint64, ok bool) {
	p, ok := ctx.Value(key{}).(proof)
	if !ok || p.attemptID != attemptID || p.generation == 0 {
		return 0, false
	}
	if stepID != p.stepKind && !strings.HasSuffix(stepID, "/"+p.stepKind) {
		return 0, false
	}
	return p.generation, true
}
