package dispatch

import (
	"context"
	"testing"
)

// A genuine grant reads back for its kind verbatim and any
// index-prefixed step of it, never a mismatched attempt or kind, a
// zero generation, or an unstamped ctx.
func TestGrantVerifyRoundTrip(t *testing.T) {
	ctx := Grant(context.Background(), "attempt-a", "run_agent", 7)
	for _, stepID := range []string{"run_agent", "0/run_agent", "1/run_agent"} {
		if gen, ok := Verify(ctx, "attempt-a", stepID); !ok || gen != 7 {
			t.Fatalf("Verify(%q) = (ok=%v gen=%d), want ok=true gen=7", stepID, ok, gen)
		}
	}
	if _, ok := Verify(ctx, "attempt-b", "0/run_agent"); ok {
		t.Fatal("proof granted for attempt-a was accepted for attempt-b")
	}
	for _, stepID := range []string{"other_step", "0/other_step", "0run_agent"} {
		if _, ok := Verify(ctx, "attempt-a", stepID); ok {
			t.Fatalf("proof granted for run_agent was accepted for step %q", stepID)
		}
	}
	if _, ok := Verify(context.Background(), "attempt-a", "run_agent"); ok {
		t.Fatal("an unstamped ctx reported a genuine proof")
	}

	zeroStamped := Grant(context.Background(), "attempt-a", "run_agent", 0)
	if _, ok := Verify(zeroStamped, "attempt-a", "run_agent"); ok {
		t.Fatal("a zero-generation grant was accepted as genuine")
	}
}

// Verify rejects every forged prefix a HasSuffix-only match would wrongly accept.
func TestVerifyRejectsForgedStepIDPrefixes(t *testing.T) {
	ctx := Grant(context.Background(), "attempt-a", "run_agent", 7)
	bogus := []string{
		"/run_agent", "bogus/run_agent", "not-a-stage/run_agent", "0/extra/run_agent",
		"01/run_agent", "-1/run_agent", "+0/run_agent", " 0/run_agent",
		"99999999999999999999999999999999/run_agent",
	}
	for _, stepID := range bogus {
		if _, ok := Verify(ctx, "attempt-a", stepID); ok {
			t.Fatalf("Verify accepted forged stepID %q", stepID)
		}
	}
}
