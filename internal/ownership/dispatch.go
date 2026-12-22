package ownership

import (
	"context"
	"sync"
)

// dispatchKey is unexported: no package can construct a value of this
// type except this one, so nothing outside ownership can present a
// matching key to context.WithValue or context.Value. DispatchMinter.Grant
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

var minterOnce sync.Once

// DispatchMinter is the sealed capability required to mint managed-
// dispatch proof: its only field is unexported, so no package can
// construct one by writing a struct literal -- Bootstrap is the only
// source, and it succeeds for at most one caller for the life of the
// process.
type DispatchMinter struct{ _ struct{} }

// Bootstrap grants the one DispatchMinter this process will ever hand
// out, exactly once: the first caller gets ok=true and a usable
// Minter; every later call, from anywhere, gets ok=false and a
// useless zero value. internal/engine's own package init is the
// intended, and in a correctly linked binary the only possible, first
// caller: Go runs every imported package's init() functions, in
// dependency order, before any of the program's own runtime code --
// including any Agent implementation's Run method, however it is
// reached -- ever executes. A caller that only tries Bootstrap from
// inside a Run method is structurally too late: every package's init
// has already finished by then, so the one Minter is already spent
// (by internal/engine, in a binary that links it, or otherwise by
// nobody at all -- never by that caller).
func Bootstrap() (DispatchMinter, bool) {
	won := false
	minterOnce.Do(func() { won = true })
	return DispatchMinter{}, won
}

// Grant returns a context carrying proof that attemptID is being
// dispatched at generation. It is a method on DispatchMinter, not a
// free function: calling it requires already holding the one Minter
// Bootstrap ever hands out, so a caller with no Minter has no way to
// mint proof for itself, however it derives attemptID or generation.
func (DispatchMinter) Grant(ctx context.Context, attemptID string, generation uint64) context.Context {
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
