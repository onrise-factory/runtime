package grant_test

import (
	"testing"

	"github.com/onrise-factory/runtime/internal/pipeline/grant"
	"github.com/onrise-factory/runtime/internal/pipeline/internal/mint"
)

// TestVerifyDelegatesToTheUnderlyingGrant proves the facade's Verify
// checks exactly what internal/pipeline/internal/mint.Grant.Verify
// would, for both an exact match and a mismatch -- this package itself
// never re-implements or loosens that check.
func TestVerifyDelegatesToTheUnderlyingGrant(t *testing.T) {
	g, err := mint.Mint("run1", "attempt1", "0/run_agent", 7)
	if err != nil {
		t.Fatal(err)
	}
	if err := grant.Verify(g, "run1", "attempt1", "0/run_agent", 7); err != nil {
		t.Fatalf("exact match rejected: %v", err)
	}
	if err := grant.Verify(g, "run1", "attempt1", "1/run_agent", 7); err == nil {
		t.Fatal("want rejection for a different step")
	}
}

// TestZeroValueGrantNeverVerifiesThroughTheFacade proves a caller that
// never obtained a real Grant -- the zero value -- is refused here too,
// not just at the underlying mint package.
func TestZeroValueGrantNeverVerifiesThroughTheFacade(t *testing.T) {
	var zero grant.Grant
	if err := grant.Verify(zero, "run1", "attempt1", "0/run_agent", 7); err == nil {
		t.Fatal("zero-value grant must never verify")
	}
}
