package components

import (
	"strings"
	"testing"
)

func TestCostBar_Proportion(t *testing.T) {
	cases := []struct {
		name       string
		label      string
		value, max float64
		wantMeter  string
		wantCost   string
	}{
		{"quarter", "Run cost", 25, 100, `<meter value="25.00" max="100.00">`, "$25.00"},
		{"full", "Run cost", 100, 100, `<meter value="100.00" max="100.00">`, "$100.00"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := render(t, CostBar(CostBarProps{Label: tc.label, Value: tc.value, Max: tc.max}))

			if !strings.Contains(got, tc.wantMeter) {
				t.Errorf("CostBar(%+v): missing meter %q, got: %s", tc, tc.wantMeter, got)
			}
			if !strings.Contains(got, `class="cost-bar-value font-mono"`) {
				t.Errorf("CostBar(%+v): missing monospace value class, got: %s", tc, got)
			}
			if !strings.Contains(got, tc.wantCost) {
				t.Errorf("CostBar(%+v): missing formatted cost %q, got: %s", tc, tc.wantCost, got)
			}
			if !strings.Contains(got, tc.label) {
				t.Errorf("CostBar(%+v): missing label text, got: %s", tc, got)
			}
		})
	}
}
