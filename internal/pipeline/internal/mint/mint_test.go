package mint

import "testing"

func TestMintRejectsIncompleteInputs(t *testing.T) {
	cases := map[string]struct {
		run, attempt, step string
		generation         uint64
	}{
		"missing run":     {"", "a", "0/run_agent", 1},
		"missing attempt": {"r", "", "0/run_agent", 1},
		"missing step":    {"r", "a", "", 1},
		"zero generation": {"r", "a", "0/run_agent", 0},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Mint(c.run, c.attempt, c.step, c.generation); err == nil {
				t.Fatal("want error for incomplete grant")
			}
		})
	}
}

func TestGrantVerifyRequiresExactMatchAndCurrentGeneration(t *testing.T) {
	g, err := Mint("run1", "attempt1", "0/run_agent", 42)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Verify("run1", "attempt1", "0/run_agent", 42); err != nil {
		t.Fatalf("exact match rejected: %v", err)
	}

	cases := map[string]struct {
		run, attempt, step string
		actualGeneration   uint64
	}{
		"different step":                {"run1", "attempt1", "1/run_agent", 42},
		"different attempt":             {"run1", "attempt2", "0/run_agent", 42},
		"different run":                 {"run2", "attempt1", "0/run_agent", 42},
		"stale/mismatched generation":   {"run1", "attempt1", "0/run_agent", 99},
		"never-bound generation (zero)": {"run1", "attempt1", "0/run_agent", 0},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if err := g.Verify(c.run, c.attempt, c.step, c.actualGeneration); err == nil {
				t.Fatalf("grant wrongly verified against run=%s attempt=%s step=%s generation=%d", c.run, c.attempt, c.step, c.actualGeneration)
			}
		})
	}
}

func TestZeroValueGrantNeverVerifies(t *testing.T) {
	var zero Grant
	if err := zero.Verify("run1", "attempt1", "0/run_agent", 42); err == nil {
		t.Fatal("zero-value grant must never verify, even against a genuinely bound generation")
	}
}
