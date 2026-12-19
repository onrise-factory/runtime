package components

import (
	"strings"
	"testing"
)

func TestErrorState_RendersIconTitleAndMessage(t *testing.T) {
	cases := []struct {
		name    string
		icon    string
		title   string
		message string
	}{
		{"with icon", "triangle-alert", "GitHub unreachable", "We could not reach GitHub. Try again shortly."},
		{"no icon", "", "Something failed", "An unexpected error occurred."},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := render(t, ErrorState(tc.icon, tc.title, tc.message))

			if !strings.Contains(got, `class="error-state"`) {
				t.Errorf("ErrorState(%q): missing error-state class, got: %s", tc.name, got)
			}
			if !strings.Contains(got, `role="alert"`) {
				t.Errorf("ErrorState(%q): missing role=alert, got: %s", tc.name, got)
			}
			if !strings.Contains(got, "<h2") || !strings.Contains(got, ">"+tc.title+"<") {
				t.Errorf("ErrorState(%q): missing title, got: %s", tc.name, got)
			}
			if !strings.Contains(got, tc.message) {
				t.Errorf("ErrorState(%q): missing message, got: %s", tc.name, got)
			}
			if tc.icon == "" {
				if strings.Contains(got, `class="icon"`) {
					t.Errorf("ErrorState(%q): expected no icon, got: %s", tc.name, got)
				}
			} else {
				want := "#icon-" + tc.icon
				if !strings.Contains(got, want) {
					t.Errorf("ErrorState(%q): expected icon reference %q, got: %s", tc.name, want, got)
				}
			}
		})
	}
}
