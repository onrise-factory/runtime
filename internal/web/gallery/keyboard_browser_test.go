package gallery

import (
	"context"
	"fmt"
	"net/http/httptest"
	"testing"

	"github.com/chromedp/chromedp"
)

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
