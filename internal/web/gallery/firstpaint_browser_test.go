package gallery

import (
	"net/http/httptest"
	"testing"

	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

func TestFirstPaint_ThemeAppliedBeforePaint(t *testing.T) {
	skipOrFailIfNoChrome(t)

	srv := httptest.NewServer(Handler())
	defer srv.Close()

	ctx, cancel := newBrowserContext(t)
	defer cancel()

	// Registered before Navigate, so it runs in the new document before
	// any of the page's own scripts (per Page.addScriptToEvaluateOnNewDocument)
	// and records the dark class's state inside the document's first
	// requestAnimationFrame callback. Reading document.documentElement
	// only after Navigate resolves would miss a flash of the wrong theme,
	// since Navigate resolves once the page has already painted.
	script := `(function () {
		window.__firstFrameDark = null;
		requestAnimationFrame(function () {
			window.__firstFrameDark = document.documentElement.classList.contains("dark");
		});
	})();`
	if _, err := chromedp.Call(ctx, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{Source: script}); err != nil {
		t.Fatalf("register first-frame script: %v", err)
	}

	url := srv.URL + "/g/layout?theme=dark"
	if err := chromedp.Do(ctx, chromedp.Navigate(url)); err != nil {
		t.Fatalf("navigate to %s: %v", url, err)
	}

	if _, err := chromedp.Run(ctx, chromedp.Poll[bool](`window.__firstFrameDark !== null`)); err != nil {
		t.Fatalf("wait for first animation frame: %v", err)
	}

	isDark, err := evalBool(ctx, `window.__firstFrameDark === true`)
	if err != nil {
		t.Fatalf("read first-frame dark state: %v", err)
	}
	if !isDark {
		t.Error("?theme=dark: html.dark was not applied by the document's first animation frame")
	}
}

func TestTranscriptTail_NoHorizontalScroll(t *testing.T) {
	skipOrFailIfNoChrome(t)

	srv := httptest.NewServer(Handler())
	defer srv.Close()

	ctx, cancel := newBrowserContext(t)
	defer cancel()

	url := srv.URL + "/g/run-detail"
	if err := chromedp.Do(ctx, chromedp.Navigate(url)); err != nil {
		t.Fatalf("navigate to %s: %v", url, err)
	}

	fits, err := evalBool(ctx, `document.scrollingElement.scrollWidth <= document.documentElement.clientWidth`)
	if err != nil {
		t.Fatalf("read scroll width: %v", err)
	}
	if !fits {
		t.Error("TranscriptTail: page scrolls horizontally with 500 long lines; expected wrapping to contain it")
	}

	lineCount, err := chromedp.Run(ctx, chromedp.Evaluate[int](`document.querySelectorAll(".transcript-tail .transcript-line").length`))
	if err != nil {
		t.Fatalf("read transcript line count: %v", err)
	}
	if lineCount != 500 {
		t.Errorf("TranscriptTail: rendered %d .transcript-line elements, want 500", lineCount)
	}

	allCorrectLength, err := chromedp.Run(ctx, chromedp.Evaluate[bool](`Array.prototype.every.call(
		document.querySelectorAll(".transcript-tail .transcript-line"),
		function (el) { return el.textContent.length === 2000; }
	)`))
	if err != nil {
		t.Fatalf("read transcript line lengths: %v", err)
	}
	if !allCorrectLength {
		t.Error("TranscriptTail: not every rendered .transcript-line is 2000 characters long")
	}
}
