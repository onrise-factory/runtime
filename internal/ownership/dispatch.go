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

// DispatchMinter is the capability required to mint managed-dispatch
// proof. Its only field, authorized, is unexported, but -- unlike a
// merely-unexported field -- Grant checks it on every call, and its
// zero value is false: a caller that writes DispatchMinter{} directly,
// or that calls Bootstrap and discards or ignores the returned bool,
// ends up with an authorized=false value whose Grant is a deliberate
// no-op (it returns ctx unchanged, stamping nothing). There is no
// value of this type, constructed any way, that mints proof unless it
// came from a Bootstrap call that itself returned ok=true.
type DispatchMinter struct{ authorized bool }

// Bootstrap grants the one authorized DispatchMinter this process will
// ever hand out, exactly once: the first caller gets ok=true and a
// Minter whose Grant actually stamps ctx; every later call, from
// anywhere -- including one that ignores the returned bool and tries
// to use the Minter anyway -- gets ok=false and a Minter whose Grant
// is a no-op, because authorized is false on that value regardless of
// what the caller does with it. internal/engine's own package init is
// the intended, and in a binary that links no other package with its
// own competing init calling Bootstrap, the only actual caller: Go
// runs every imported package's init() functions, in dependency
// order, before any of the program's own runtime code -- including
// any Agent implementation's Run method, however it is reached --
// ever executes, so a caller that only tries Bootstrap from inside a
// Run method is always too late to win it. This process ordering is a
// property of which packages this binary happens to link, not a
// boundary this type enforces on its own; see ManagedDispatchGeneration
// and this package's dispatch_test.go for what Grant verifies at use
// time regardless of how a DispatchMinter value was obtained.
func Bootstrap() (DispatchMinter, bool) {
	won := false
	minterOnce.Do(func() { won = true })
	return DispatchMinter{authorized: won}, won
}

// Grant returns a context carrying proof that attemptID is being
// dispatched at generation -- but only if m is actually authorized.
// An unauthorized Minter (the zero value, or one from a Bootstrap call
// that returned ok=false) leaves ctx completely unchanged: there is no
// way to construct or obtain an authorized value except through a
// winning Bootstrap call, so a caller with no real Minter has no way
// to mint proof for itself, however it derives attemptID or
// generation, and however it constructs or discards its own
// DispatchMinter value.
func (m DispatchMinter) Grant(ctx context.Context, attemptID string, generation uint64) context.Context {
	if !m.authorized {
		return ctx
	}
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
