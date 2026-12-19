package components

import (
	"strings"
	"testing"
)

func TestStatusBadge_States(t *testing.T) {
	cases := []struct {
		state string
		icon  string // "" for states that render no icon
		label string
	}{
		{"queued", "clock", "Queued"},
		{"running", "loader", "Running"},
		{"waiting_approval", "circle-alert", "Waiting approval"},
		{"blocked", "ban", "Blocked"},
		{"needs_reconcile", "triangle-alert", "Needs reconcile"},
		{"succeeded", "circle-check", "Succeeded"},
		{"failed", "circle-x", "Failed"},
		{"cancelled", "circle-dot", "Cancelled"},
		{"garbage-value", "", "garbage-value"},
	}

	for _, tc := range cases {
		t.Run(tc.state, func(t *testing.T) {
			got := render(t, StatusBadge(tc.state))

			if !strings.Contains(got, `data-state="`+tc.state+`"`) {
				t.Errorf("StatusBadge(%q): missing data-state attribute, got: %s", tc.state, got)
			}
			if !strings.Contains(got, tc.label+"</span>") {
				t.Errorf("StatusBadge(%q): missing label %q, got: %s", tc.state, tc.label, got)
			}
			if tc.icon == "" {
				if strings.Contains(got, `class="icon"`) {
					t.Errorf("StatusBadge(%q): expected no icon, got: %s", tc.state, got)
				}
			} else {
				want := "#icon-" + tc.icon
				if !strings.Contains(got, want) {
					t.Errorf("StatusBadge(%q): expected icon reference %q, got: %s", tc.state, want, got)
				}
			}
		})
	}
}
