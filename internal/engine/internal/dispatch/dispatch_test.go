package dispatch

import (
	"context"
	"testing"
)

// TestGrantVerifyRoundTrip is the pure, trusted-engine-side proof of
// Grant/Verify's own scoping: a genuine grant reads back exactly for
// the attempt, step and generation it was made for, and never for a
// mismatched attempt, a mismatched step, a zero generation, or an
// unstamped ctx.
func TestGrantVerifyRoundTrip(t *testing.T) {
	ctx := Grant(context.Background(), "attempt-a", "run_agent", 7)

	if gen, ok := Verify(ctx, "attempt-a", "run_agent"); !ok || gen != 7 {
		t.Fatalf("Verify = (ok=%v gen=%d), want ok=true gen=7", ok, gen)
	}
	if _, ok := Verify(ctx, "attempt-b", "run_agent"); ok {
		t.Fatal("proof granted for attempt-a was accepted for attempt-b")
	}
	if _, ok := Verify(ctx, "attempt-a", "other_step"); ok {
		t.Fatal("proof granted for run_agent was accepted for a different step")
	}
	if _, ok := Verify(context.Background(), "attempt-a", "run_agent"); ok {
		t.Fatal("an unstamped ctx reported a genuine proof")
	}

	zeroStamped := Grant(context.Background(), "attempt-a", "run_agent", 0)
	if _, ok := Verify(zeroStamped, "attempt-a", "run_agent"); ok {
		t.Fatal("a zero-generation grant was accepted as genuine")
	}
}
