package components

import (
	"strings"
	"testing"
)

func TestFilterBar_RendersSelectsAndSearch(t *testing.T) {
	cases := []struct {
		name        string
		selects     []FilterSelect
		searchValue string
	}{
		{
			name: "empty",
			selects: []FilterSelect{
				{Name: "state", Label: "State", Options: []FilterOption{
					{Value: "", Label: "All states"},
					{Value: "running", Label: "Running"},
				}, Selected: ""},
				{Name: "factory", Label: "Factory", Options: []FilterOption{
					{Value: "", Label: "All factories"},
					{Value: "onrise", Label: "ONRISE"},
				}, Selected: ""},
			},
			searchValue: "",
		},
		{
			name: "with values",
			selects: []FilterSelect{
				{Name: "state", Label: "State", Options: []FilterOption{
					{Value: "", Label: "All states"},
					{Value: "running", Label: "Running"},
				}, Selected: "running"},
				{Name: "factory", Label: "Factory", Options: []FilterOption{
					{Value: "", Label: "All factories"},
					{Value: "onrise", Label: "ONRISE"},
				}, Selected: "onrise"},
			},
			searchValue: "retry issue",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := render(t, FilterBar(tc.selects, tc.searchValue))

			if !strings.Contains(got, `class="toolbar"`) {
				t.Errorf("FilterBar(%q): missing toolbar class, got: %s", tc.name, got)
			}
			if !strings.Contains(got, `role="search"`) {
				t.Errorf("FilterBar(%q): missing role=search, got: %s", tc.name, got)
			}

			for _, sel := range tc.selects {
				if !strings.Contains(got, `aria-label="`+sel.Label+`"`) {
					t.Errorf("FilterBar(%q): missing aria-label %q, got: %s", tc.name, sel.Label, got)
				}
				for _, opt := range sel.Options {
					wantOpen := `value="` + opt.Value + `"`
					if !strings.Contains(got, wantOpen) {
						t.Errorf("FilterBar(%q): missing option value %q, got: %s", tc.name, opt.Value, got)
					}
					if opt.Value == sel.Selected && sel.Selected != "" {
						wantSelected := `value="` + opt.Value + `" selected`
						if !strings.Contains(got, wantSelected) {
							t.Errorf("FilterBar(%q): expected option %q to carry selected, got: %s", tc.name, opt.Value, got)
						}
					}
				}
			}

			if !strings.Contains(got, `type="search"`) {
				t.Errorf("FilterBar(%q): missing search input, got: %s", tc.name, got)
			}
			if !strings.Contains(got, `value="`+tc.searchValue+`"`) {
				t.Errorf("FilterBar(%q): missing search input value %q, got: %s", tc.name, tc.searchValue, got)
			}
		})
	}
}
