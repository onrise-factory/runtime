package gallery

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"
)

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
