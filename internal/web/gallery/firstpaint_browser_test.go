package gallery

import (
	"net/http/httptest"
	"testing"

	"github.com/chromedp/chromedp"
)

func TestFirstPaint_ThemeAppliedBeforePaint(t *testing.T) {
	skipOrFailIfNoChrome(t)

	srv := httptest.NewServer(Handler())
	defer srv.Close()

	ctx, cancel := newBrowserContext(t)
	defer cancel()

	url := srv.URL + "/g/layout?theme=dark"
	if err := chromedp.Do(ctx, chromedp.Navigate(url)); err != nil {
		t.Fatalf("navigate to %s: %v", url, err)
	}

	isDark, err := evalBool(ctx, `document.documentElement.classList.contains("dark")`)
	if err != nil {
		t.Fatalf("read dark class: %v", err)
	}
	if !isDark {
		t.Error("?theme=dark: html.dark was not applied by the time Navigate resolved")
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
}
