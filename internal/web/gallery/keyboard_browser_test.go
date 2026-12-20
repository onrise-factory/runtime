package gallery

import (
	"context"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

// focusRingSettle is how long to wait after a focus change before reading
// the focused element's computed outline colour. Basecoat gives .btn and
// [role="tab"] elements a "transition-property: all" rule, so their
// outline colour animates in over ~150-200ms rather than snapping
// instantly; reading it sooner catches an intermediate, not-yet-Cobalt
// value. Plain elements with no such transition (the sidebar/theme/
// density toggles above) don't need this wait.
const focusRingSettle = 250 * time.Millisecond

// maxTabStops bounds how many Tab key presses tabToElement will try before
// giving up, so a broken tab order fails the test instead of looping
// forever.
const maxTabStops = 60

func evalString(ctx context.Context, script string) (string, error) {
	return chromedp.Run(ctx, chromedp.Evaluate[string](script))
}

func evalBool(ctx context.Context, script string) (bool, error) {
	return chromedp.Run(ctx, chromedp.Evaluate[bool](script))
}

// tabToElement presses Tab (via input.DispatchKeyEvent, never
// chromedp.Click) until document.activeElement matches selector, or fails
// after maxTabStops presses.
func tabToElement(ctx context.Context, selector string) error {
	script := fmt.Sprintf(`document.activeElement !== null && document.activeElement.matches(%q)`, selector)
	for i := 0; i < maxTabStops; i++ {
		if err := chromedp.Do(ctx, chromedp.KeyEvent("\t")); err != nil {
			return fmt.Errorf("press Tab: %w", err)
		}
		matches, err := evalBool(ctx, script)
		if err != nil {
			return fmt.Errorf("evaluate active element: %w", err)
		}
		if matches {
			return nil
		}
	}
	return fmt.Errorf("no element matching %q reachable within %d Tab presses", selector, maxTabStops)
}

// activeElementAttr reads an attribute of the currently focused element, or
// "" if it is absent.
func activeElementAttr(ctx context.Context, attr string) (string, error) {
	return evalString(ctx, fmt.Sprintf(`document.activeElement.getAttribute(%q) || ""`, attr))
}

// activeElementHasVisibleFocusRing reads the focused element's computed
// outline, which the Cobalt :focus-visible rule sets.
func activeElementHasVisibleFocusRing(ctx context.Context) (bool, error) {
	return evalBool(ctx, `getComputedStyle(document.activeElement).outlineStyle !== "none"`)
}

// cobaltOutlineRGB is #0047ab (the :focus-visible rule's colour) as the
// rgb() string getComputedStyle reports.
const cobaltOutlineRGB = "rgb(0, 71, 171)"

// activeElementFocusRingIsCobalt reports whether the focused element's
// computed outline colour is the Cobalt the :focus-visible rule sets.
func activeElementFocusRingIsCobalt(ctx context.Context) (bool, error) {
	got, err := evalString(ctx, `getComputedStyle(document.activeElement).outlineColor`)
	if err != nil {
		return false, err
	}
	return got == cobaltOutlineRGB, nil
}

func TestSidebarToggle_KeyboardOperable(t *testing.T) {
	skipOrFailIfNoChrome(t)

	srv := httptest.NewServer(Handler())
	defer srv.Close()

	ctx, cancel := newBrowserContext(t)
	defer cancel()

	layoutURL := srv.URL + "/g/layout"
	if err := chromedp.Do(ctx, chromedp.Navigate(layoutURL)); err != nil {
		t.Fatalf("navigate to %s: %v", layoutURL, err)
	}

	if err := tabToElement(ctx, ".sidebar-collapse-toggle"); err != nil {
		t.Fatalf("sidebar collapse toggle: %v", err)
	}
	if label, err := activeElementAttr(ctx, "aria-label"); err != nil {
		t.Fatalf("read aria-label: %v", err)
	} else if label != "Collapse sidebar" {
		t.Errorf("sidebar collapse toggle: aria-label = %q, want \"Collapse sidebar\"", label)
	}
	if hasRing, err := activeElementHasVisibleFocusRing(ctx); err != nil {
		t.Fatalf("read focus ring: %v", err)
	} else if !hasRing {
		t.Error("sidebar collapse toggle: no visible focus ring while focused")
	}
	if isCobalt, err := activeElementFocusRingIsCobalt(ctx); err != nil {
		t.Fatalf("read focus ring colour: %v", err)
	} else if !isCobalt {
		t.Error("sidebar collapse toggle: focus ring is not Cobalt")
	}

	if err := chromedp.Do(ctx, chromedp.KeyEvent("\r")); err != nil {
		t.Fatalf("press Enter: %v", err)
	}

	collapsed, err := evalString(ctx, `document.querySelector(".sidebar").getAttribute("data-collapsed")`)
	if err != nil {
		t.Fatalf("read data-collapsed: %v", err)
	}
	if collapsed != "true" {
		t.Errorf("after Enter on the collapse toggle: data-collapsed = %q, want \"true\"", collapsed)
	}
	if label, err := activeElementAttr(ctx, "aria-label"); err != nil {
		t.Fatalf("read aria-label: %v", err)
	} else if label != "Expand sidebar" {
		t.Errorf("after collapsing: aria-label = %q, want \"Expand sidebar\"", label)
	}

	// Reload and confirm the client-side persistence is real, not just
	// present in markup.
	if err := chromedp.Do(ctx, chromedp.Navigate(layoutURL)); err != nil {
		t.Fatalf("reload %s: %v", layoutURL, err)
	}
	collapsed, err = evalString(ctx, `document.querySelector(".sidebar").getAttribute("data-collapsed")`)
	if err != nil {
		t.Fatalf("read data-collapsed after reload: %v", err)
	}
	if collapsed != "true" {
		t.Errorf("after reload: data-collapsed = %q, want \"true\" (collapse did not persist)", collapsed)
	}
}

func TestThemeAndDensityToggles_KeyboardOperable(t *testing.T) {
	skipOrFailIfNoChrome(t)

	srv := httptest.NewServer(Handler())
	defer srv.Close()

	ctx, cancel := newBrowserContext(t)
	defer cancel()

	layoutURL := srv.URL + "/g/layout"
	if err := chromedp.Do(ctx, chromedp.Navigate(layoutURL)); err != nil {
		t.Fatalf("navigate to %s: %v", layoutURL, err)
	}

	if err := tabToElement(ctx, `[data-action="toggle-theme"]`); err != nil {
		t.Fatalf("theme toggle: %v", err)
	}
	if hasRing, err := activeElementHasVisibleFocusRing(ctx); err != nil {
		t.Fatalf("read focus ring: %v", err)
	} else if !hasRing {
		t.Error("theme toggle: no visible focus ring while focused")
	}
	if isCobalt, err := activeElementFocusRingIsCobalt(ctx); err != nil {
		t.Fatalf("read focus ring colour: %v", err)
	} else if !isCobalt {
		t.Error("theme toggle: focus ring is not Cobalt")
	}

	wasDark, err := evalBool(ctx, `document.documentElement.classList.contains("dark")`)
	if err != nil {
		t.Fatalf("read dark class: %v", err)
	}
	if err := chromedp.Do(ctx, chromedp.KeyEvent(" ")); err != nil {
		t.Fatalf("press Space: %v", err)
	}
	isDark, err := evalBool(ctx, `document.documentElement.classList.contains("dark")`)
	if err != nil {
		t.Fatalf("read dark class: %v", err)
	}
	if isDark == wasDark {
		t.Errorf("theme toggle: Space did not change the dark class (was %v, still %v)", wasDark, isDark)
	}

	if err := tabToElement(ctx, `[data-action="toggle-density"]`); err != nil {
		t.Fatalf("density toggle: %v", err)
	}
	if hasRing, err := activeElementHasVisibleFocusRing(ctx); err != nil {
		t.Fatalf("read focus ring: %v", err)
	} else if !hasRing {
		t.Error("density toggle: no visible focus ring while focused")
	}
	if isCobalt, err := activeElementFocusRingIsCobalt(ctx); err != nil {
		t.Fatalf("read focus ring colour: %v", err)
	} else if !isCobalt {
		t.Error("density toggle: focus ring is not Cobalt")
	}

	if err := chromedp.Do(ctx, chromedp.KeyEvent(" ")); err != nil {
		t.Fatalf("press Space: %v", err)
	}
	density, err := evalString(ctx, `document.documentElement.getAttribute("data-density")`)
	if err != nil {
		t.Fatalf("read data-density: %v", err)
	}
	if density != "compact" {
		t.Errorf("density toggle: data-density = %q, want \"compact\"", density)
	}
}

// TestPaginationAndDensityToggle_KeyboardOperable proves AC3: Pagination's
// prev/next controls on /g/data, and the existing density toggle on a
// different page, are both reachable by Tab alone and both show the
// Cobalt focus ring while focused.
func TestPaginationAndDensityToggle_KeyboardOperable(t *testing.T) {
	skipOrFailIfNoChrome(t)

	srv := httptest.NewServer(Handler())
	defer srv.Close()

	ctx, cancel := newBrowserContext(t)
	defer cancel()

	dataURL := srv.URL + "/g/data"
	if err := chromedp.Do(ctx, chromedp.Navigate(dataURL)); err != nil {
		t.Fatalf("navigate to %s: %v", dataURL, err)
	}

	// Pagination/middle is the only /g/data variant with both prev and
	// next enabled: Pagination/first's prev and Pagination/last's next
	// are disabled, hence not Tab stops, so the first reachable
	// .pagination-prev and the .pagination-next immediately after it in
	// tab order both belong to Pagination/middle.
	if err := tabToElement(ctx, ".pagination-prev"); err != nil {
		t.Fatalf("pagination prev: %v", err)
	}
	if hasRing, err := activeElementHasVisibleFocusRing(ctx); err != nil {
		t.Fatalf("read focus ring: %v", err)
	} else if !hasRing {
		t.Error("pagination prev: no visible focus ring while focused")
	}
	if isCobalt, err := activeElementFocusRingIsCobalt(ctx); err != nil {
		t.Fatalf("read focus ring colour: %v", err)
	} else if !isCobalt {
		t.Error("pagination prev: focus ring is not Cobalt")
	}

	if err := tabToElement(ctx, ".pagination-next"); err != nil {
		t.Fatalf("pagination next: %v", err)
	}
	if hasRing, err := activeElementHasVisibleFocusRing(ctx); err != nil {
		t.Fatalf("read focus ring: %v", err)
	} else if !hasRing {
		t.Error("pagination next: no visible focus ring while focused")
	}
	if isCobalt, err := activeElementFocusRingIsCobalt(ctx); err != nil {
		t.Fatalf("read focus ring colour: %v", err)
	} else if !isCobalt {
		t.Error("pagination next: focus ring is not Cobalt")
	}

	// Re-confirm the existing density toggle still works on a different
	// page now that /g/data's own tab stops exist elsewhere in the
	// gallery; TestThemeAndDensityToggles_KeyboardOperable already proves
	// it activates by keyboard and switches compact mode.
	layoutURL := srv.URL + "/g/layout"
	if err := chromedp.Do(ctx, chromedp.Navigate(layoutURL)); err != nil {
		t.Fatalf("navigate to %s: %v", layoutURL, err)
	}
	if err := tabToElement(ctx, `[data-action="toggle-density"]`); err != nil {
		t.Fatalf("density toggle: %v", err)
	}
	if hasRing, err := activeElementHasVisibleFocusRing(ctx); err != nil {
		t.Fatalf("read focus ring: %v", err)
	} else if !hasRing {
		t.Error("density toggle: no visible focus ring while focused")
	}
	if isCobalt, err := activeElementFocusRingIsCobalt(ctx); err != nil {
		t.Fatalf("read focus ring colour: %v", err)
	} else if !isCobalt {
		t.Error("density toggle: focus ring is not Cobalt")
	}
}

func TestGateCard_KeyboardOperable(t *testing.T) {
	skipOrFailIfNoChrome(t)

	srv := httptest.NewServer(Handler())
	defer srv.Close()

	ctx, cancel := newBrowserContext(t)
	defer cancel()

	actionsURL := srv.URL + "/g/actions"
	if err := chromedp.Do(ctx, chromedp.Navigate(actionsURL)); err != nil {
		t.Fatalf("navigate to %s: %v", actionsURL, err)
	}

	if err := tabToElement(ctx, `.gate-card .btn[data-variant="primary"]`); err != nil {
		t.Fatalf("approve button: %v", err)
	}
	if err := chromedp.Do(ctx, chromedp.Sleep(focusRingSettle)); err != nil {
		t.Fatalf("settle: %v", err)
	}
	if isCobalt, err := activeElementFocusRingIsCobalt(ctx); err != nil {
		t.Fatalf("read focus ring colour: %v", err)
	} else if !isCobalt {
		t.Error("GateCard approve button: focus ring is not Cobalt")
	}

	if err := tabToElement(ctx, `.gate-card [data-dialog-target="gate-123-reject"]`); err != nil {
		t.Fatalf("reject opener: %v", err)
	}
	if err := chromedp.Do(ctx, chromedp.Sleep(focusRingSettle)); err != nil {
		t.Fatalf("settle: %v", err)
	}
	if isCobalt, err := activeElementFocusRingIsCobalt(ctx); err != nil {
		t.Fatalf("read focus ring colour: %v", err)
	} else if !isCobalt {
		t.Error("GateCard reject opener: focus ring is not Cobalt")
	}

	if err := chromedp.Do(ctx, chromedp.KeyEvent("\r")); err != nil {
		t.Fatalf("press Enter: %v", err)
	}
	open, err := evalBool(ctx, `document.getElementById("gate-123-reject").open`)
	if err != nil {
		t.Fatalf("read dialog.open: %v", err)
	}
	if !open {
		t.Error("GateCard reject opener: Enter did not open the confirmation dialog")
	}
}

func TestDialog_KeyboardOperableWithFocusReturn(t *testing.T) {
	skipOrFailIfNoChrome(t)

	srv := httptest.NewServer(Handler())
	defer srv.Close()

	ctx, cancel := newBrowserContext(t)
	defer cancel()

	actionsURL := srv.URL + "/g/actions"
	if err := chromedp.Do(ctx, chromedp.Navigate(actionsURL)); err != nil {
		t.Fatalf("navigate to %s: %v", actionsURL, err)
	}

	if err := tabToElement(ctx, `[data-dialog-target="demo-reject"]`); err != nil {
		t.Fatalf("dialog opener: %v", err)
	}
	if err := chromedp.Do(ctx, chromedp.KeyEvent("\r")); err != nil {
		t.Fatalf("press Enter: %v", err)
	}
	open, err := evalBool(ctx, `document.getElementById("demo-reject").open`)
	if err != nil {
		t.Fatalf("read dialog.open: %v", err)
	}
	if !open {
		t.Fatal("dialog opener: Enter did not open the dialog")
	}

	if err := tabToElement(ctx, `#demo-reject [data-action="close-dialog"]`); err != nil {
		t.Fatalf("dialog close control: %v", err)
	}
	if err := chromedp.Do(ctx, chromedp.Sleep(focusRingSettle)); err != nil {
		t.Fatalf("settle: %v", err)
	}
	if isCobalt, err := activeElementFocusRingIsCobalt(ctx); err != nil {
		t.Fatalf("read focus ring colour: %v", err)
	} else if !isCobalt {
		t.Error("dialog close control: focus ring is not Cobalt")
	}

	if err := chromedp.Do(ctx, chromedp.KeyEvent("\r")); err != nil {
		t.Fatalf("press Enter on close control: %v", err)
	}
	open, err = evalBool(ctx, `document.getElementById("demo-reject").open`)
	if err != nil {
		t.Fatalf("read dialog.open after close: %v", err)
	}
	if open {
		t.Error("dialog close control: dialog still open after Enter")
	}

	returned, err := evalBool(ctx, `document.activeElement.matches('[data-dialog-target="demo-reject"]')`)
	if err != nil {
		t.Fatalf("read active element: %v", err)
	}
	if !returned {
		t.Error("dialog: focus did not return to the opener after closing")
	}

	// Escape closes a native <dialog> by itself (browser default) and
	// still fires "close" — the opener already has focus here, so this
	// proves that path returns focus too, not just the explicit
	// close-dialog controls above.
	if err := chromedp.Do(ctx, chromedp.KeyEvent("\r")); err != nil {
		t.Fatalf("press Enter to reopen: %v", err)
	}
	open, err = evalBool(ctx, `document.getElementById("demo-reject").open`)
	if err != nil {
		t.Fatalf("read dialog.open after reopen: %v", err)
	}
	if !open {
		t.Fatal("dialog opener: Enter did not reopen the dialog")
	}

	if err := chromedp.Do(ctx, chromedp.KeyEvent(kb.Escape)); err != nil {
		t.Fatalf("press Escape: %v", err)
	}
	open, err = evalBool(ctx, `document.getElementById("demo-reject").open`)
	if err != nil {
		t.Fatalf("read dialog.open after Escape: %v", err)
	}
	if open {
		t.Error("dialog: Escape did not close the dialog")
	}

	returnedAfterEscape, err := evalBool(ctx, `document.activeElement.matches('[data-dialog-target="demo-reject"]')`)
	if err != nil {
		t.Fatalf("read active element after Escape: %v", err)
	}
	if !returnedAfterEscape {
		t.Error("dialog: focus did not return to the opener after Escape")
	}
}

func TestTabs_KeyboardOperable(t *testing.T) {
	skipOrFailIfNoChrome(t)

	srv := httptest.NewServer(Handler())
	defer srv.Close()

	ctx, cancel := newBrowserContext(t)
	defer cancel()

	runDetailURL := srv.URL + "/g/run-detail"
	if err := chromedp.Do(ctx, chromedp.Navigate(runDetailURL)); err != nil {
		t.Fatalf("navigate to %s: %v", runDetailURL, err)
	}

	if err := tabToElement(ctx, "#run-tabs-tab-logs"); err != nil {
		t.Fatalf("first tab: %v", err)
	}
	if err := chromedp.Do(ctx, chromedp.Sleep(focusRingSettle)); err != nil {
		t.Fatalf("settle: %v", err)
	}
	if isCobalt, err := activeElementFocusRingIsCobalt(ctx); err != nil {
		t.Fatalf("read focus ring colour: %v", err)
	} else if !isCobalt {
		t.Error("Tabs: first tab's focus ring is not Cobalt")
	}
	if selected, err := activeElementAttr(ctx, "aria-selected"); err != nil {
		t.Fatalf("read aria-selected: %v", err)
	} else if selected != "true" {
		t.Errorf("Tabs: first tab aria-selected = %q, want \"true\"", selected)
	}

	if err := chromedp.Do(ctx, chromedp.KeyEvent(kb.ArrowRight)); err != nil {
		t.Fatalf("press ArrowRight: %v", err)
	}
	if err := chromedp.Do(ctx, chromedp.Sleep(focusRingSettle)); err != nil {
		t.Fatalf("settle: %v", err)
	}
	matches, err := evalBool(ctx, `document.activeElement.matches("#run-tabs-tab-cost")`)
	if err != nil {
		t.Fatalf("read active element: %v", err)
	}
	if !matches {
		t.Fatal("Tabs: ArrowRight did not move focus to the second tab")
	}
	if selected, err := activeElementAttr(ctx, "aria-selected"); err != nil {
		t.Fatalf("read aria-selected: %v", err)
	} else if selected != "true" {
		t.Errorf("Tabs: second tab aria-selected = %q, want \"true\" after ArrowRight", selected)
	}
	if isCobalt, err := activeElementFocusRingIsCobalt(ctx); err != nil {
		t.Fatalf("read focus ring colour: %v", err)
	} else if !isCobalt {
		t.Error("Tabs: second tab's focus ring is not Cobalt after ArrowRight")
	}
	panelHidden, err := evalBool(ctx, `document.getElementById("run-tabs-panel-cost").hidden`)
	if err != nil {
		t.Fatalf("read cost panel hidden: %v", err)
	}
	if panelHidden {
		t.Error("Tabs: cost panel still hidden after ArrowRight selected its tab")
	}

	if err := chromedp.Do(ctx, chromedp.KeyEvent(kb.ArrowLeft)); err != nil {
		t.Fatalf("press ArrowLeft: %v", err)
	}
	matches, err = evalBool(ctx, `document.activeElement.matches("#run-tabs-tab-logs")`)
	if err != nil {
		t.Fatalf("read active element: %v", err)
	}
	if !matches {
		t.Error("Tabs: ArrowLeft did not move focus back to the first tab")
	}

	// Enter and Space must activate a focused tab too, not just the
	// arrow keys' automatic activation. Roving tabindex keeps an
	// unselected tab out of the normal Tab order (tabindex="-1"), so it
	// is focused directly here, the way a screen reader's virtual cursor
	// or browse mode would, rather than via tabToElement or ArrowRight
	// (which would select it itself and defeat the point of the check).
	if _, err := evalString(ctx, `document.getElementById("run-tabs-tab-cost").focus(); "ok"`); err != nil {
		t.Fatalf("focus second tab directly: %v", err)
	}
	if selected, err := activeElementAttr(ctx, "aria-selected"); err != nil {
		t.Fatalf("read aria-selected: %v", err)
	} else if selected != "false" {
		t.Fatalf("Tabs: second tab aria-selected = %q before activating it, want \"false\"", selected)
	}
	if err := chromedp.Do(ctx, chromedp.KeyEvent("\r")); err != nil {
		t.Fatalf("press Enter: %v", err)
	}
	if selected, err := evalString(ctx, `document.getElementById("run-tabs-tab-cost").getAttribute("aria-selected")`); err != nil {
		t.Fatalf("read aria-selected: %v", err)
	} else if selected != "true" {
		t.Errorf("Tabs: second tab aria-selected = %q after Enter, want \"true\"", selected)
	}
	if panelHidden, err := evalBool(ctx, `document.getElementById("run-tabs-panel-cost").hidden`); err != nil {
		t.Fatalf("read cost panel hidden: %v", err)
	} else if panelHidden {
		t.Error("Tabs: cost panel still hidden after Enter activated its tab")
	}

	if _, err := evalString(ctx, `document.getElementById("run-tabs-tab-gates").focus(); "ok"`); err != nil {
		t.Fatalf("focus third tab directly: %v", err)
	}
	if selected, err := activeElementAttr(ctx, "aria-selected"); err != nil {
		t.Fatalf("read aria-selected: %v", err)
	} else if selected != "false" {
		t.Fatalf("Tabs: third tab aria-selected = %q before activating it, want \"false\"", selected)
	}
	if err := chromedp.Do(ctx, chromedp.KeyEvent(" ")); err != nil {
		t.Fatalf("press Space: %v", err)
	}
	if selected, err := evalString(ctx, `document.getElementById("run-tabs-tab-gates").getAttribute("aria-selected")`); err != nil {
		t.Fatalf("read aria-selected: %v", err)
	} else if selected != "true" {
		t.Errorf("Tabs: third tab aria-selected = %q after Space, want \"true\"", selected)
	}
	if panelHidden, err := evalBool(ctx, `document.getElementById("run-tabs-panel-gates").hidden`); err != nil {
		t.Fatalf("read gates panel hidden: %v", err)
	} else if panelHidden {
		t.Error("Tabs: gates panel still hidden after Space activated its tab")
	}
}
