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

// waitForWidth polls, rather than sleeping a fixed duration, until
// selector's computed width settles to want. .sidebar has `transition:
// width 0.15s ease` (app.css:24-26); how long that takes to visually
// settle depends on how loaded the machine running the test is — a fixed
// sleep tuned for a local run was too short on a slower CI runner (the
// same class of flake keyboard_browser_test.go's waitForCobaltFocusRing
// already documents for a different transition).
func waitForWidth(ctx context.Context, selector, want string) error {
	predicate := fmt.Sprintf(`getComputedStyle(document.querySelector(%q)).width === %q`, selector, want)
	_, err := chromedp.Run(ctx, chromedp.Poll[bool](predicate, chromedp.WithPollingTimeout(5*time.Second)))
	return err
}

// assertSidebarWidths checks that both .sidebar itself and its nav child
// have settled to want, waiting out the collapse/expand transition on
// each before reading it.
func assertSidebarWidths(t *testing.T, ctx context.Context, want string) {
	t.Helper()
	for _, selector := range []string{".sidebar", ".sidebar > nav"} {
		if err := waitForWidth(ctx, selector, want); err != nil {
			t.Fatalf("wait for %s width to settle to %s: %v", selector, want, err)
		}
		width, err := chromedp.Run(ctx, chromedp.Evaluate[string](fmt.Sprintf(`getComputedStyle(document.querySelector(%q)).width`, selector)))
		if err != nil {
			t.Fatalf("read %s width: %v", selector, err)
		}
		if width != want {
			t.Errorf("%s width = %q, want %q", selector, width, want)
		}
	}
}

// assertToggleIsClickable checks that a real pointer click landing at the
// centre of .sidebar-collapse-toggle's own on-screen box actually hits
// the toggle (or an element nested inside it, e.g. an icon), not some
// other element layered on top of it. This is what catches the Basecoat
// ".sidebar>nav" overlay regression (app.css's own override) without
// hard-coding the fix's implementation.
func assertToggleIsClickable(t *testing.T, ctx context.Context) {
	t.Helper()
	hit, err := chromedp.Run(ctx, chromedp.Evaluate[bool](`(function(){
		var toggle = document.querySelector(".sidebar-collapse-toggle");
		var r = toggle.getBoundingClientRect();
		var el = document.elementFromPoint(r.x + r.width / 2, r.y + r.height / 2);
		return toggle === el || toggle.contains(el);
	})()`))
	if err != nil {
		t.Fatalf("check toggle hit-testing: %v", err)
	}
	if !hit {
		t.Error("a pointer click at .sidebar-collapse-toggle's own centre would not hit it")
	}
}

// TestComputedStyle_Sidebar checks AC1: .sidebar is 216px wide by default
// and 56px once collapsed, on /g/layout.
func TestComputedStyle_Sidebar(t *testing.T) {
	skipOrFailIfNoChrome(t)

	srv := httptest.NewServer(Handler())
	defer srv.Close()

	ctx, cancel := newBrowserContext(t)
	defer cancel()

	if err := chromedp.Do(ctx, chromedp.EmulateViewport(1440, 900), chromedp.Navigate(srv.URL+"/g/layout")); err != nil {
		t.Fatalf("navigate to /g/layout: %v", err)
	}
	assertSidebarWidths(t, ctx, "216px")
	assertToggleIsClickable(t, ctx)

	if err := chromedp.Do(ctx, chromedp.Click(chromedp.CSS(".sidebar-collapse-toggle"))); err != nil {
		t.Fatalf("click sidebar collapse toggle: %v", err)
	}
	assertSidebarWidths(t, ctx, "56px")
}

// TestComputedStyle_SidebarPersists checks AC2: the collapsed state
// survives a reload, in both directions.
func TestComputedStyle_SidebarPersists(t *testing.T) {
	skipOrFailIfNoChrome(t)

	srv := httptest.NewServer(Handler())
	defer srv.Close()

	ctx, cancel := newBrowserContext(t)
	defer cancel()

	if err := chromedp.Do(ctx, chromedp.EmulateViewport(1440, 900), chromedp.Navigate(srv.URL+"/g/layout")); err != nil {
		t.Fatalf("navigate to /g/layout: %v", err)
	}
	if err := chromedp.Do(ctx, chromedp.Click(chromedp.CSS(".sidebar-collapse-toggle"))); err != nil {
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
	assertSidebarWidths(t, ctx, "56px")

	if err := chromedp.Do(ctx, chromedp.Click(chromedp.CSS(".sidebar-collapse-toggle"))); err != nil {
		t.Fatalf("click sidebar collapse toggle again: %v", err)
	}
	if err := chromedp.Do(ctx, chromedp.Reload()); err != nil {
		t.Fatalf("reload after expanding: %v", err)
	}
	assertSidebarWidths(t, ctx, "216px")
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
