package ownership

import (
	"context"
	"testing"
)

// TestDispatchMinterSealing is Factory #100 pass 5's regression. At
// 53ae94f, DispatchMinter{} -- the zero value, constructible by any
// caller with a plain composite literal or a bare `var` declaration --
// and a DispatchMinter returned from a Bootstrap call whose ok result
// was ignored, both still minted a usable stamp: Grant called
// context.WithValue unconditionally, regardless of how its receiver
// was obtained. This proves both of those values' Grant is now a
// no-op, that the one genuinely authorized Minter this process ever
// hands out still mints a working proof, and that the proof it mints
// is scoped to exactly the attempt and generation it was granted for.
func TestDispatchMinterSealing(t *testing.T) {
	ctx := context.Background()

	// A caller that declares a zero value directly, with no Bootstrap
	// call at all, gets no proof: Grant leaves ctx unchanged.
	var zero DispatchMinter
	if got := zero.Grant(ctx, "attempt-a", 7); got != ctx {
		t.Fatal("zero-value DispatchMinter.Grant stamped ctx; want it left unchanged")
	}
	if _, ok := ManagedDispatchGeneration(zero.Grant(ctx, "attempt-a", 7), "attempt-a"); ok {
		t.Fatal("zero-value DispatchMinter minted a usable proof")
	}

	// The one real Bootstrap call this process will ever win -- this
	// test file imports nothing that could have raced it, so this is
	// genuinely the first call.
	real, ok := Bootstrap()
	if !ok {
		t.Fatal("first Bootstrap call in this process unexpectedly failed")
	}
	stamped := real.Grant(ctx, "attempt-a", 7)
	if gen, ok := ManagedDispatchGeneration(stamped, "attempt-a"); !ok || gen != 7 {
		t.Fatalf("genuine Minter's Grant read back as (ok=%v gen=%d), want ok=true gen=7", ok, gen)
	}
	// Scoped to exactly the attempt it was granted for: presenting
	// the same stamped ctx for a different attempt ID must not pass.
	if _, ok := ManagedDispatchGeneration(stamped, "attempt-b"); ok {
		t.Fatal("proof granted for attempt-a was accepted for a different attempt (attempt-b)")
	}

	// A second Bootstrap call in this same process: ok=false, and a
	// caller that ignores that result and uses the returned Minter
	// anyway still gets no proof.
	stolen, ok := Bootstrap()
	if ok {
		t.Fatal("second Bootstrap call in this process unexpectedly succeeded")
	}
	if got := stolen.Grant(ctx, "attempt-a", 7); got != ctx {
		t.Fatal("DispatchMinter from a failed Bootstrap call minted a stamp when its ok result was ignored")
	}
}
