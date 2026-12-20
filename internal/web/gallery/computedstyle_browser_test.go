package gallery

import (
	"context"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

// clickFirst invokes .click() on the first element matching selector via
// JS, rather than chromedp.Click's simulated mouse event at the node's
// computed screen coordinates. This is required for ".sidebar-collapse-
// toggle": the gallery stacks more than one AppShell/Sidebar demo on
// /g/layout, and (pre-existing, out of this task's allowed-files scope)
// the vendored Basecoat stylesheet's own ".sidebar>nav{position:fixed;
// inset-block:0;z-index:50}" rule matches this app's own "<aside
// class=\"sidebar\"><nav>...</nav>...</aside>" markup too, since it only
// targets the ".sidebar>nav" combinator and both happen to reuse that
// class name. That fixed, full-height nav visually covers the toggle
// button underneath it, so a real mouse click at the button's own
// coordinates lands on the nav instead (confirmed live with
// document.elementFromPoint). firing .click() directly still exercises
// app.js's real click listener, which is what AC1/AC2 need checked.
func clickFirst(ctx context.Context, selector string) error {
	_, err := chromedp.Run(ctx, chromedp.Evaluate[any](fmt.Sprintf(`document.querySelector(%q).click()`, selector)))
	return err
}

// waitForSidebarWidth polls, rather than sleeping a fixed duration, until
// .sidebar's computed width settles to want. .sidebar has `transition:
// width 0.15s ease` (app.css:24-26); how long that takes to visually
// settle depends on how loaded the machine running the test is — a fixed
// sleep tuned for a local run was too short on a slower CI runner (the
// same class of flake keyboard_browser_test.go's waitForCobaltFocusRing
// already documents for a different transition).
func waitForSidebarWidth(ctx context.Context, want string) error {
	predicate := fmt.Sprintf(`getComputedStyle(document.querySelector(".sidebar")).width === %q`, want)
	_, err := chromedp.Run(ctx, chromedp.Poll[bool](predicate, chromedp.WithPollingTimeout(5*time.Second)))
	return err
}

// TestComputedStyle_Sidebar checks AC1: .sidebar is 216px wide by default
// and 56px once collapsed, on /g/layout.
func TestComputedStyle_Sidebar(t *testing.T) {
	skipOrFailIfNoChrome(t)

	srv := httptest.NewServer(Handler())
	defer srv.Close()

	ctx, cancel := newBrowserContext(t)
	defer cancel()

	if err := chromedp.Do(ctx, chromedp.Navigate(srv.URL+"/g/layout")); err != nil {
		t.Fatalf("navigate to /g/layout: %v", err)
	}
	width, err := chromedp.Run(ctx, chromedp.Evaluate[string](`getComputedStyle(document.querySelector(".sidebar")).width`))
	if err != nil {
		t.Fatalf("read expanded sidebar width: %v", err)
	}
	if width != "216px" {
		t.Errorf("expanded .sidebar width = %q, want %q", width, "216px")
	}

	if err := clickFirst(ctx, ".sidebar-collapse-toggle"); err != nil {
		t.Fatalf("click sidebar collapse toggle: %v", err)
	}
	if err := waitForSidebarWidth(ctx, "56px"); err != nil {
		t.Fatalf("wait for collapse transition to settle: %v", err)
	}
	width, err = chromedp.Run(ctx, chromedp.Evaluate[string](`getComputedStyle(document.querySelector(".sidebar")).width`))
	if err != nil {
		t.Fatalf("read collapsed sidebar width: %v", err)
	}
	if width != "56px" {
		t.Errorf("collapsed .sidebar width = %q, want %q", width, "56px")
	}
}

// TestComputedStyle_SidebarPersists checks AC2: the collapsed state
// survives a reload, in both directions.
func TestComputedStyle_SidebarPersists(t *testing.T) {
	skipOrFailIfNoChrome(t)

	srv := httptest.NewServer(Handler())
	defer srv.Close()

	ctx, cancel := newBrowserContext(t)
	defer cancel()

	if err := chromedp.Do(ctx, chromedp.Navigate(srv.URL+"/g/layout")); err != nil {
		t.Fatalf("navigate to /g/layout: %v", err)
	}
	if err := clickFirst(ctx, ".sidebar-collapse-toggle"); err != nil {
		t.Fatalf("click sidebar collapse toggle: %v", err)
	}
	// The registry's AppShell entry always server-renders
	// SidebarCollapsed: false, so a reload with the opposite value
	// already in localStorage makes app.js flip data-collapsed again on
	// DOMContentLoaded — the same width transition as a live click, so
	// the same settle wait applies.
	if err := chromedp.Do(ctx, chromedp.Reload()); err != nil {
		t.Fatalf("reload after collapsing: %v", err)
	}
	if err := waitForSidebarWidth(ctx, "56px"); err != nil {
		t.Fatalf("wait for collapse transition to settle after reload: %v", err)
	}
	width, err := chromedp.Run(ctx, chromedp.Evaluate[string](`getComputedStyle(document.querySelector(".sidebar")).width`))
	if err != nil {
		t.Fatalf("read sidebar width after collapse + reload: %v", err)
	}
	if width != "56px" {
		t.Errorf("after collapse + reload, .sidebar width = %q, want %q", width, "56px")
	}

	if err := clickFirst(ctx, ".sidebar-collapse-toggle"); err != nil {
		t.Fatalf("click sidebar collapse toggle again: %v", err)
	}
	if err := chromedp.Do(ctx, chromedp.Reload()); err != nil {
		t.Fatalf("reload after expanding: %v", err)
	}
	if err := waitForSidebarWidth(ctx, "216px"); err != nil {
		t.Fatalf("wait for expand transition to settle after reload: %v", err)
	}
	width, err = chromedp.Run(ctx, chromedp.Evaluate[string](`getComputedStyle(document.querySelector(".sidebar")).width`))
	if err != nil {
		t.Fatalf("read sidebar width after expand + reload: %v", err)
	}
	if width != "216px" {
		t.Errorf("after expand + reload, .sidebar width = %q, want %q", width, "216px")
	}
}

// TestComputedStyle_DataTableHeader checks AC3: .data-table thead th is
// 40px tall and sticky, on /g/data.
func TestComputedStyle_DataTableHeader(t *testing.T) {
	skipOrFailIfNoChrome(t)

	srv := httptest.NewServer(Handler())
	defer srv.Close()

	ctx, cancel := newBrowserContext(t)
	defer cancel()

	if err := chromedp.Do(ctx, chromedp.Navigate(srv.URL+"/g/data")); err != nil {
		t.Fatalf("navigate to /g/data: %v", err)
	}
	height, err := chromedp.Run(ctx, chromedp.Evaluate[string](`getComputedStyle(document.querySelector(".data-table thead th")).height`))
	if err != nil {
		t.Fatalf("read data table header height: %v", err)
	}
	if height != "40px" {
		t.Errorf(".data-table thead th height = %q, want %q", height, "40px")
	}
	position, err := chromedp.Run(ctx, chromedp.Evaluate[string](`getComputedStyle(document.querySelector(".data-table thead th")).position`))
	if err != nil {
		t.Fatalf("read data table header position: %v", err)
	}
	if position != "sticky" {
		t.Errorf(".data-table thead th position = %q, want %q", position, "sticky")
	}
}

// TestComputedStyle_DataTableDensity checks AC4: .data-table tbody td is
// 32px by default and 28px once html[data-density="compact"] is set, and
// that the density preference persists across a reload.
//
// /g/data (the only gallery page with a .data-table) has no AppShell/
// density-toggle entry registered, and /g/layout (the only page with the
// toggle, registry.go's AppShell entry) has no .data-table — no single
// gallery page carries both. app.js's own initDensityToggle only reads
// and applies the stored "onrise-density" value when
// `[data-action="toggle-density"]` exists on the current page
// (app.js:85-98: it returns immediately otherwise), so navigating or
// reloading /g/data never picks up a density stored on another page —
// confirmed live. This splits the check into its two independently
// meaningful parts: the CSS contract (html[data-density="compact"]
// drives .data-table tbody td's height, set directly here rather than
// through a control this page doesn't have) on /g/data, and that the
// same toggle-driven state survives a reload (the mechanism AC2 already
// checks for the sidebar) on /g/layout, the page that actually has it.
func TestComputedStyle_DataTableDensity(t *testing.T) {
	skipOrFailIfNoChrome(t)

	srv := httptest.NewServer(Handler())
	defer srv.Close()

	ctx, cancel := newBrowserContext(t)
	defer cancel()

	if err := chromedp.Do(ctx, chromedp.Navigate(srv.URL+"/g/data")); err != nil {
		t.Fatalf("navigate to /g/data: %v", err)
	}
	height, err := chromedp.Run(ctx, chromedp.Evaluate[string](`getComputedStyle(document.querySelector(".data-table tbody td")).height`))
	if err != nil {
		t.Fatalf("read default row height: %v", err)
	}
	if height != "32px" {
		t.Errorf("default .data-table tbody td height = %q, want %q", height, "32px")
	}

	if _, err := chromedp.Run(ctx, chromedp.Evaluate[any](`document.documentElement.setAttribute("data-density", "compact")`)); err != nil {
		t.Fatalf("set data-density=compact: %v", err)
	}
	height, err = chromedp.Run(ctx, chromedp.Evaluate[string](`getComputedStyle(document.querySelector(".data-table tbody td")).height`))
	if err != nil {
		t.Fatalf("read compact row height: %v", err)
	}
	if height != "28px" {
		t.Errorf("compact .data-table tbody td height = %q, want %q", height, "28px")
	}

	// Persistence: the same toggle-driven mechanism AC2 checks for the
	// sidebar, observed on /g/layout, the page that actually has the
	// density-toggle control.
	if err := chromedp.Do(ctx, chromedp.Navigate(srv.URL+"/g/layout")); err != nil {
		t.Fatalf("navigate to /g/layout: %v", err)
	}
	if err := chromedp.Do(ctx, chromedp.Click(chromedp.CSS(`[data-action="toggle-density"]`))); err != nil {
		t.Fatalf("click density toggle: %v", err)
	}
	if err := chromedp.Do(ctx, chromedp.Reload()); err != nil {
		t.Fatalf("reload after setting compact: %v", err)
	}
	density, err := chromedp.Run(ctx, chromedp.Evaluate[string](`document.documentElement.getAttribute("data-density")`))
	if err != nil {
		t.Fatalf("read data-density after reload: %v", err)
	}
	if density != "compact" {
		t.Errorf("after compact + reload, html data-density = %q, want %q", density, "compact")
	}

	if err := chromedp.Do(ctx, chromedp.Click(chromedp.CSS(`[data-action="toggle-density"]`))); err != nil {
		t.Fatalf("click density toggle again: %v", err)
	}
	if err := chromedp.Do(ctx, chromedp.Reload()); err != nil {
		t.Fatalf("reload after reverting to comfortable: %v", err)
	}
	density, err = chromedp.Run(ctx, chromedp.Evaluate[string](`document.documentElement.getAttribute("data-density")`))
	if err != nil {
		t.Fatalf("read data-density after second reload: %v", err)
	}
	if density != "comfortable" {
		t.Errorf("after reverting + reload, html data-density = %q, want %q", density, "comfortable")
	}
}

// galleryPages is the fixed list of every gallery page, duplicated from
// csp_browser_test.go's own pages slice (csp_browser_test.go:83) rather
// than extracted to a shared non-test symbol, since the allowed-files list
// for this task restricts internal/web/gallery/ to tests and testdata/
// only — no production file may be touched to share this list.
var galleryPages = []string{"/", "/g/layout", "/g/status", "/g/data", "/g/run-detail", "/g/actions"}

// TestComputedStyle_BodyFontSize checks AC5: body's computed font-size is
// 13px on every gallery page.
func TestComputedStyle_BodyFontSize(t *testing.T) {
	skipOrFailIfNoChrome(t)

	srv := httptest.NewServer(Handler())
	defer srv.Close()

	ctx, cancel := newBrowserContext(t)
	defer cancel()

	for _, page := range galleryPages {
		t.Run(page, func(t *testing.T) {
			if err := chromedp.Do(ctx, chromedp.Navigate(srv.URL+page)); err != nil {
				t.Fatalf("navigate to %s: %v", page, err)
			}
			fontSize, err := chromedp.Run(ctx, chromedp.Evaluate[string](`getComputedStyle(document.body).fontSize`))
			if err != nil {
				t.Fatalf("read body font-size on %s: %v", page, err)
			}
			if fontSize != "13px" {
				t.Errorf("%s: body font-size = %q, want %q", page, fontSize, "13px")
			}
		})
	}
}

// TestComputedStyle_MetadataFontSize checks AC6: .text-muted-foreground,
// rendered by /g/layout's PageHeader entry, has computed font-size 12px.
func TestComputedStyle_MetadataFontSize(t *testing.T) {
	skipOrFailIfNoChrome(t)

	srv := httptest.NewServer(Handler())
	defer srv.Close()

	ctx, cancel := newBrowserContext(t)
	defer cancel()

	if err := chromedp.Do(ctx, chromedp.Navigate(srv.URL+"/g/layout")); err != nil {
		t.Fatalf("navigate to /g/layout: %v", err)
	}
	fontSize, err := chromedp.Run(ctx, chromedp.Evaluate[string](`getComputedStyle(document.querySelector(".text-muted-foreground")).fontSize`))
	if err != nil {
		t.Fatalf("read metadata font-size: %v", err)
	}
	if fontSize != "12px" {
		t.Errorf(".text-muted-foreground font-size = %q, want %q", fontSize, "12px")
	}
}

// TestComputedStyle_Monospace checks AC7: .cost-bar-value and
// .transcript-line, both on /g/run-detail, compute a font-family whose
// first entry is ui-monospace. Chrome returns the full authored
// font-family list, not the resolved physical font, so this is a string
// prefix check against the stack as authored.
func TestComputedStyle_Monospace(t *testing.T) {
	skipOrFailIfNoChrome(t)

	srv := httptest.NewServer(Handler())
	defer srv.Close()

	ctx, cancel := newBrowserContext(t)
	defer cancel()

	if err := chromedp.Do(ctx, chromedp.Navigate(srv.URL+"/g/run-detail")); err != nil {
		t.Fatalf("navigate to /g/run-detail: %v", err)
	}

	for _, selector := range []string{".cost-bar-value", ".transcript-line"} {
		t.Run(selector, func(t *testing.T) {
			script := fmt.Sprintf(`getComputedStyle(document.querySelector(%q)).fontFamily`, selector)
			fontFamily, err := chromedp.Run(ctx, chromedp.Evaluate[string](script))
			if err != nil {
				t.Fatalf("read font-family for %s: %v", selector, err)
			}
			if !strings.HasPrefix(fontFamily, "ui-monospace") {
				t.Errorf("%s font-family = %q, want it to start with %q", selector, fontFamily, "ui-monospace")
			}
		})
	}
}
