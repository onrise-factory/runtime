package components

import (
	"strings"
	"testing"
)

func testNavItems() []NavItem {
	return []NavItem{
		{Label: "Runs", Icon: "list-checks", Href: "/runs"},
		{Label: "Repositories", Icon: "layers", Href: "/repos"},
	}
}

func testNavSection() NavSection {
	return NavSection{
		Label: "Settings",
		Icon:  "settings",
		Items: []NavItem{
			{Label: "General", Icon: "settings", Href: "/settings/general"},
			{Label: "Approvals", Icon: "list-checks", Href: "/settings/approvals"},
		},
	}
}

func TestSidebar_CollapsibleSection(t *testing.T) {
	got := render(t, Sidebar(testNavItems(), testNavSection(), false))

	if !strings.Contains(got, "<details") {
		t.Errorf("Sidebar: missing <details> collapsible section, got: %s", got)
	}
	if !strings.Contains(got, "<summary") {
		t.Errorf("Sidebar: missing <summary>, got: %s", got)
	}
	if !strings.Contains(got, "Settings</span>") && !strings.Contains(got, "Settings</summary>") {
		t.Errorf("Sidebar: collapsible section missing its label %q, got: %s", "Settings", got)
	}
	if !strings.Contains(got, "General</span>") && !strings.Contains(got, "General</a>") {
		t.Errorf("Sidebar: collapsible section missing nested item %q, got: %s", "General", got)
	}
}

func TestSidebar_CollapsedAttribute(t *testing.T) {
	expanded := render(t, Sidebar(testNavItems(), testNavSection(), false))
	if !strings.Contains(expanded, `data-collapsed="false"`) {
		t.Errorf("Sidebar(collapsed=false): missing data-collapsed=\"false\", got: %s", expanded)
	}
	if !strings.HasPrefix(strings.TrimSpace(expanded), "<aside") {
		t.Errorf("Sidebar must render <aside> as its root element, got: %s", expanded)
	}

	collapsed := render(t, Sidebar(testNavItems(), testNavSection(), true))
	if !strings.Contains(collapsed, `data-collapsed="true"`) {
		t.Errorf("Sidebar(collapsed=true): missing data-collapsed=\"true\", got: %s", collapsed)
	}
}

func TestSidebar_CollapseToggle(t *testing.T) {
	expanded := render(t, Sidebar(testNavItems(), testNavSection(), false))
	if !strings.Contains(expanded, `aria-label="Collapse sidebar"`) {
		t.Errorf("Sidebar(collapsed=false): collapse toggle missing aria-label, got: %s", expanded)
	}

	collapsed := render(t, Sidebar(testNavItems(), testNavSection(), true))
	if !strings.Contains(collapsed, `aria-label="Expand sidebar"`) {
		t.Errorf("Sidebar(collapsed=true): collapse toggle missing aria-label, got: %s", collapsed)
	}
	if !strings.Contains(collapsed, `<button`) {
		t.Errorf("Sidebar: collapse toggle must be a <button>, got: %s", collapsed)
	}
}
