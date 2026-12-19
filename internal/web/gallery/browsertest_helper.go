package gallery

import (
	"context"
	"os"
	"testing"

	"github.com/chromedp/chromedp"
)

// chromeAvailable reports whether chromedp can launch a local Chrome or
// Chromium binary, without leaving a page open.
func chromeAvailable() bool {
	allocCtx, cancel := chromedp.NewExecAllocator(context.Background(), chromedp.DefaultExecAllocatorOptions[:]...)
	defer cancel()
	ctx, cancel2 := chromedp.NewContext(allocCtx)
	defer cancel2()
	return chromedp.Do(ctx, chromedp.Navigate("about:blank")) == nil
}

// skipOrFailIfNoChrome skips the test when no local Chrome is found outside
// CI, and fails it when CI is set — CI must never silently skip a browser
// check.
func skipOrFailIfNoChrome(t *testing.T) {
	t.Helper()
	if chromeAvailable() {
		return
	}
	if os.Getenv("CI") == "" {
		t.Skip("no local Chrome found")
	}
	t.Fatal("no Chrome found in CI — chromedp requires Chrome preinstalled on the runner")
}

// newBrowserContext starts a Chrome instance with network name resolution
// disabled (chromedp.Flag "host-resolver-rules"), so only loopback IP
// literals resolve; any accidental reference to a real hostname fails
// loudly as a network error instead of silently reaching the internet.
func newBrowserContext(t *testing.T) (context.Context, context.CancelFunc) {
	t.Helper()

	opts := append(append([]chromedp.ExecAllocatorOption{}, chromedp.DefaultExecAllocatorOptions[:]...),
		chromedp.Flag("host-resolver-rules", "MAP * 0.0.0.0"),
	)
	allocCtx, cancelAlloc := chromedp.NewExecAllocator(context.Background(), opts...)
	ctx, cancelCtx := chromedp.NewContext(allocCtx)

	return ctx, func() {
		cancelCtx()
		cancelAlloc()
	}
}
