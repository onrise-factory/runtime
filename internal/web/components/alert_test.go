package components

import (
	"strings"
	"testing"
)

func TestAlert_Severities(t *testing.T) {
	cases := []struct {
		severity string
		icon     string
		message  string
	}{
		{"info", "circle-alert", "Deployment succeeded."},
		{"warning", "triangle-alert", "Disk usage is high."},
	}

	for _, tc := range cases {
		t.Run(tc.severity, func(t *testing.T) {
			got := render(t, Alert(AlertProps{Severity: tc.severity, Message: tc.message}))

			if !strings.Contains(got, `data-severity="`+tc.severity+`"`) {
				t.Errorf("Alert(%q): missing data-severity attribute, got: %s", tc.severity, got)
			}
			want := "#icon-" + tc.icon
			if !strings.Contains(got, want) {
				t.Errorf("Alert(%q): expected icon reference %q, got: %s", tc.severity, want, got)
			}
			if !strings.Contains(got, tc.message) {
				t.Errorf("Alert(%q): missing message text, got: %s", tc.severity, got)
			}
		})
	}
}
