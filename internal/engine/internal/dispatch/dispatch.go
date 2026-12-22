// Package dispatch is nested under internal/engine, so Go's own
// internal-import rule restricts it to code rooted at internal/engine:
// nothing under internal/executor/host, internal/pipeline, or
// anywhere else can import it, enforced by the compiler, not
// convention. internal/engine's own trusted dispatch is this
// package's only legitimate caller of Grant; Verify is the read-only
// counterpart internal/engine/admission re-exports for consumers,
// like internal/executor/host, that cannot import this package (or
// internal/engine, which would pull in DBOS) at all.
package dispatch

import "context"

// key is unexported: no package can construct a value of this type
// except this one, so nothing outside this package can present a
// matching key to context.WithValue or context.Value.
type key struct{}

// proof is the claim that attemptID's stepID was dispatched for
// generation by a genuinely trusted caller. Its fields are
// unexported: a caller can only ever read generation back through
// Verify, never retrieve or reconstruct this struct itself.
type proof struct {
	attemptID  string
	stepID     string
	generation uint64
}

// Grant returns a context carrying proof that attemptID's stepID is
// being dispatched at generation. Call this only from
// internal/engine's own trusted dispatch, immediately after it has
// verified, fresh, that this exact attempt is really managed and
// admitted: the import restriction above, not a capability check
// here, is what keeps this exclusive to internal/engine's own tree.
func Grant(ctx context.Context, attemptID, stepID string, generation uint64) context.Context {
	return context.WithValue(ctx, key{}, proof{attemptID: attemptID, stepID: stepID, generation: generation})
}

// Verify reports the generation ctx's dispatch proof carries for
// exactly attemptID and stepID, and whether a genuine one was present
// at all. A missing, mismatched, or zero-generation proof always
// reports ok=false -- zero is never treated as a valid grant, forged
// or otherwise.
func Verify(ctx context.Context, attemptID, stepID string) (generation uint64, ok bool) {
	p, ok := ctx.Value(key{}).(proof)
	if !ok || p.attemptID != attemptID || p.stepID != stepID || p.generation == 0 {
		return 0, false
	}
	return p.generation, true
}
