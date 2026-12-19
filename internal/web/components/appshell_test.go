package components

import (
	"strings"
	"testing"
)

func testAppShellProps() AppShellProps {
	return AppShellProps{
		Title:            "ONRISE",
		NavItems:         testNavItems(),
		NavSection:       testNavSection(),
		SidebarCollapsed: false,
		Content:          "Page content goes here.",
	}
}

// TestAppShell_HtmxConfigMeta pins AC7's literal contract: AppShell's own
// rendered markup must include the htmx-config meta tag, so any page that
// renders AppShell carries the configuration even if it does not also
// render Head.
func TestAppShell_HtmxConfigMeta(t *testing.T) {
	got := render(t, AppShell(testAppShellProps()))

	want := `<meta name="htmx-config" content='{"allowEval":false,"allowScriptTags":false,"includeIndicatorStyles":false}'>`
	if !strings.Contains(got, want) {
		t.Errorf("AppShell: missing exact htmx-config meta tag, got: %s", got)
	}
}

func TestAppShell_SidebarIsFirstAside(t *testing.T) {
	got := render(t, AppShell(testAppShellProps()))

	firstAside := strings.Index(got, "<aside")
	if firstAside == -1 {
		t.Fatalf("AppShell: no <aside> element found, got: %s", got)
	}
	if strings.Contains(got[:firstAside], "<aside") {
		t.Fatalf("unreachable: duplicate <aside> before the first occurrence")
	}
	if !strings.Contains(got[firstAside:], `class="sidebar"`) {
		t.Errorf("AppShell: the first <aside> is not the Sidebar, got: %s", got)
	}
}

func TestAppShell_ThemeAndDensityToggles(t *testing.T) {
	got := render(t, AppShell(testAppShellProps()))

	if !strings.Contains(got, `data-action="toggle-theme"`) {
		t.Errorf("AppShell: missing theme toggle control, got: %s", got)
	}
	if !strings.Contains(got, `data-action="toggle-density"`) {
		t.Errorf("AppShell: missing density toggle control, got: %s", got)
	}
}
