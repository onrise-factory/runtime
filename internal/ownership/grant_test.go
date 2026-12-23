//go:build linux || darwin

package ownership

import "testing"

func TestMintStepGrantRejectsIncompleteInputs(t *testing.T) {
	cases := map[string]struct {
		run, attempt, step string
		generation          uint64
	}{
		"missing run":        {"", "a", "0/run_agent", 1},
		"missing attempt":    {"r", "", "0/run_agent", 1},
		"invalid attempt":    {"r", "not/valid", "0/run_agent", 1},
		"missing step":       {"r", "a", "", 1},
		"zero generation":    {"r", "a", "0/run_agent", 0},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := MintStepGrant(c.run, c.attempt, c.step, c.generation); err == nil {
				t.Fatal("want error for incomplete grant")
			}
		})
	}
}

func TestStepGrantVerifyRequiresExactMatch(t *testing.T) {
	g, err := MintStepGrant("run1", "attempt1", "0/run_agent", 42)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Verify("run1", "attempt1", "0/run_agent"); err != nil {
		t.Fatalf("exact match rejected: %v", err)
	}

	cases := map[string]struct{ run, attempt, step string }{
		"different step":    {"run1", "attempt1", "1/run_agent"},
		"different attempt": {"run1", "attempt2", "0/run_agent"},
		"different run":     {"run2", "attempt1", "0/run_agent"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if err := g.Verify(c.run, c.attempt, c.step); err == nil {
				t.Fatalf("grant for run=%s attempt=%s step=%s wrongly authorized run=%s attempt=%s step=%s",
					"run1", "attempt1", "0/run_agent", c.run, c.attempt, c.step)
			}
		})
	}
}

func TestStepGrantZeroValueNeverVerifies(t *testing.T) {
	var zero StepGrant
	if err := zero.Verify("run1", "attempt1", "0/run_agent"); err == nil {
		t.Fatal("zero-value grant must never verify")
	}
}
