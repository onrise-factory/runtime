package gallery

import (
	"context"
	"fmt"
	"os"
	"testing"

	"github.com/chromedp/chromedp"
)

// chromeExecPath returns the Chrome binary path to use, or "" to let
// chromedp fall back to its own lookup. It prefers CHROME_BIN, the
// environment variable GitHub's hosted Ubuntu runners set to
// /usr/bin/google-chrome (actions/runner-images'
// images/ubuntu/scripts/build/install-google-chrome.sh writes it to
// /etc/environment). chromedp's own findExecPath only tries a fixed list
// of binary names via exec.LookPath and never consults CHROME_BIN, so
// without this it can miss a runner-provided Chrome.
func chromeExecPath() string {
	return os.Getenv("CHROME_BIN")
}

// browserExecAllocatorOptions returns the ExecAllocatorOptions shared by
// every browser test: chromedp's defaults, plus the runner's CHROME_BIN
// when set, plus --no-sandbox (chromedp only adds that automatically when
// running as root; CI runners commonly run as an unprivileged user where
// Chrome still needs it to start).
func browserExecAllocatorOptions(extra ...chromedp.ExecAllocatorOption) []chromedp.ExecAllocatorOption {
	opts := append(append([]chromedp.ExecAllocatorOption{}, chromedp.DefaultExecAllocatorOptions[:]...),
		chromedp.Flag("no-sandbox", true),
	)
	if path := chromeExecPath(); path != "" {
		opts = append(opts, chromedp.ExecPath(path))
	}
	return append(opts, extra...)
}

// chromeAvailable reports whether chromedp can launch a local Chrome or
// Chromium binary, without leaving a page open, and the error from trying
// if it could not.
func chromeAvailable() (bool, error) {
	allocCtx, cancel := chromedp.NewExecAllocator(context.Background(), browserExecAllocatorOptions()...)
	defer cancel()
	ctx, cancel2 := chromedp.NewContext(allocCtx)
	defer cancel2()
	err := chromedp.Do(ctx, chromedp.Navigate("about:blank"))
	return err == nil, err
}

// skipOrFailIfNoChrome skips the test when no local Chrome is found outside
// CI, and fails it when CI is set — CI must never silently skip a browser
// check.
func skipOrFailIfNoChrome(t *testing.T) {
	t.Helper()
	ok, err := chromeAvailable()
	if ok {
		return
	}
	if os.Getenv("CI") == "" {
		t.Skip("no local Chrome found")
	}
	t.Fatal(fmt.Errorf("no Chrome found in CI — chromedp requires Chrome preinstalled on the runner: %w", err))
}

// newBrowserContext starts a Chrome instance with network name resolution
// disabled (chromedp.Flag "host-resolver-rules"), so only loopback IP
// literals resolve; any accidental reference to a real hostname fails
// loudly as a network error instead of silently reaching the internet.
func newBrowserContext(t *testing.T) (context.Context, context.CancelFunc) {
	t.Helper()

	opts := browserExecAllocatorOptions(
		chromedp.Flag("host-resolver-rules", "MAP * 0.0.0.0"),
	)
	allocCtx, cancelAlloc := chromedp.NewExecAllocator(context.Background(), opts...)
	ctx, cancelCtx := chromedp.NewContext(allocCtx)

	return ctx, func() {
		cancelCtx()
		cancelAlloc()
	}
}

func TestChromeExecPath_PrefersCHROME_BIN(t *testing.T) {
	t.Setenv("CHROME_BIN", "/usr/bin/google-chrome")
	if got := chromeExecPath(); got != "/usr/bin/google-chrome" {
		t.Errorf("chromeExecPath() = %q, want %q", got, "/usr/bin/google-chrome")
	}
}

func TestChromeExecPath_EmptyWhenUnset(t *testing.T) {
	t.Setenv("CHROME_BIN", "")
	if got := chromeExecPath(); got != "" {
		t.Errorf("chromeExecPath() = %q, want empty so chromedp falls back to its own lookup", got)
	}
}
