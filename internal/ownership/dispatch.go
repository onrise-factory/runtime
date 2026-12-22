package ownership

import "context"

// dispatchKey is unexported: no package can construct a value of this
// type except this one, so nothing outside ownership can present a
// matching key to context.WithValue or context.Value. GrantManagedDispatch
// and ManagedDispatchGeneration are the only way in or out.
type dispatchKey struct{}

// dispatchProof is the claim that attemptID's step was dispatched for
// generation by a genuinely trusted caller. Its fields are unexported:
// a caller can only ever read generation back through
// ManagedDispatchGeneration, never retrieve or reconstruct this struct
// itself.
type dispatchProof struct {
	attemptID  string
	generation uint64
}

// GrantManagedDispatch returns a context carrying proof that attemptID
// is being dispatched at generation. Call this only from a trusted
// dispatch path that has itself just verified real, current admission
// for this exact attempt and generation -- internal/engine's own
// runAttempt, immediately before it calls runStep, is the one sanctioned
// caller. It is not a capability for any other caller to mint for
// itself: ManagedDispatchGeneration is the read-only, verifying
// counterpart every other package should use instead.
func GrantManagedDispatch(ctx context.Context, attemptID string, generation uint64) context.Context {
	return context.WithValue(ctx, dispatchKey{}, dispatchProof{attemptID: attemptID, generation: generation})
}

// ManagedDispatchGeneration reports the generation ctx's dispatch proof
// carries for exactly attemptID, and whether a genuine one was present
// at all. A missing, mismatched, or zero-generation proof always
// reports ok=false -- zero is never treated as a valid grant, forged
// or otherwise.
func ManagedDispatchGeneration(ctx context.Context, attemptID string) (generation uint64, ok bool) {
	proof, ok := ctx.Value(dispatchKey{}).(dispatchProof)
	if !ok || proof.attemptID != attemptID || proof.generation == 0 {
		return 0, false
	}
	return proof.generation, true
}
