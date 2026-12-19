package components

import (
	"strings"
	"testing"
)

func TestEmptyState_RendersIconTitleAndMessage(t *testing.T) {
	cases := []struct {
		name    string
		icon    string
		title   string
		message string
	}{
		{"with icon", "list-checks", "No runs yet", "Runs you start will show up here."},
		{"no icon", "", "Page failed to load", "Something went wrong while loading this page."},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := render(t, EmptyState(tc.icon, tc.title, tc.message))

			if !strings.Contains(got, `class="empty-state"`) {
				t.Errorf("EmptyState(%q): missing empty-state class, got: %s", tc.name, got)
			}
			if !strings.Contains(got, `role="status"`) {
				t.Errorf("EmptyState(%q): missing role=status, got: %s", tc.name, got)
			}
			if !strings.Contains(got, "<h2") || !strings.Contains(got, ">"+tc.title+"<") {
				t.Errorf("EmptyState(%q): missing title, got: %s", tc.name, got)
			}
			if !strings.Contains(got, tc.message) {
				t.Errorf("EmptyState(%q): missing message, got: %s", tc.name, got)
			}
			if tc.icon == "" {
				if strings.Contains(got, `class="icon"`) {
					t.Errorf("EmptyState(%q): expected no icon, got: %s", tc.name, got)
				}
			} else {
				want := "#icon-" + tc.icon
				if !strings.Contains(got, want) {
					t.Errorf("EmptyState(%q): expected icon reference %q, got: %s", tc.name, want, got)
				}
			}
		})
	}
}
