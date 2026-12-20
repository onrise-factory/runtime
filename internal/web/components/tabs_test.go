package components

import (
	"strings"
	"testing"
)

func TestTabs_RendersTablistAndPanels(t *testing.T) {
	tabs := []Tab{
		{ID: "logs", Label: "Logs", Body: "Log output."},
		{ID: "cost", Label: "Cost", Body: "Cost breakdown."},
		{ID: "gates", Label: "Gates", Body: "Approval gates."},
	}

	got := render(t, Tabs(TabsProps{ID: "run-tabs", Tabs: tabs}))

	if n := strings.Count(got, `role="tab"`); n != len(tabs) {
		t.Errorf("Tabs: got %d role=\"tab\" elements, want %d, got: %s", n, len(tabs), got)
	}
	if n := strings.Count(got, `role="tabpanel"`); n != len(tabs) {
		t.Errorf("Tabs: got %d role=\"tabpanel\" elements, want %d, got: %s", n, len(tabs), got)
	}

	for _, tab := range tabs {
		wantTabID := "run-tabs-tab-" + tab.ID
		wantPanelID := "run-tabs-panel-" + tab.ID
		if !strings.Contains(got, `id="`+wantTabID+`"`) {
			t.Errorf("Tabs: missing tab id %q, got: %s", wantTabID, got)
		}
		if !strings.Contains(got, `id="`+wantPanelID+`"`) {
			t.Errorf("Tabs: missing panel id %q, got: %s", wantPanelID, got)
		}
		if !strings.Contains(got, `aria-controls="`+wantPanelID+`"`) {
			t.Errorf("Tabs: tab %q missing aria-controls=%q, got: %s", tab.ID, wantPanelID, got)
		}
		if !strings.Contains(got, `aria-labelledby="`+wantTabID+`"`) {
			t.Errorf("Tabs: panel %q missing aria-labelledby=%q, got: %s", tab.ID, wantTabID, got)
		}
		if !strings.Contains(got, tab.Label) {
			t.Errorf("Tabs: missing label %q, got: %s", tab.Label, got)
		}
		if !strings.Contains(got, tab.Body) {
			t.Errorf("Tabs: missing body %q, got: %s", tab.Body, got)
		}
	}

	if n := strings.Count(got, `tabindex="0"`); n != 1 {
		t.Errorf("Tabs: got %d tabindex=\"0\" tabs, want exactly 1, got: %s", n, got)
	}
	if n := strings.Count(got, `aria-selected="true"`); n != 1 {
		t.Errorf("Tabs: got %d aria-selected=\"true\" tabs, want exactly 1, got: %s", n, got)
	}
	if n := strings.Count(got, "hidden"); n != len(tabs)-1 {
		t.Errorf("Tabs: got %d hidden panels, want %d (all but the first tab's), got: %s", n, len(tabs)-1, got)
	}
}
