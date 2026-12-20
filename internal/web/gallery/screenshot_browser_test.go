package gallery

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/remote"
)

// galleryThemes is the fixed pair of themes every gallery page supports,
// matching csp_browser_test.go's own themes slice (csp_browser_test.go:84).
var galleryThemes = []string{"light", "dark"}

// screenshotMismatchThreshold is the Owner-decided tolerance (0.1% of
// pixels) a screenshot comparison may differ by before a TestScreenshot
// case fails.
const screenshotMismatchThreshold = 0.001

// screenshotPageName maps a gallery page path to the file-name-safe name
// its baseline PNG uses under testdata/screenshots/, e.g. "/" -> "index",
// "/g/layout" -> "layout".
func screenshotPageName(page string) string {
	if page == "/" {
		return "index"
	}
	return page[len("/g/"):]
}

// decodePNG reads and decodes a PNG file from disk.
func decodePNG(path string) (image.Image, error) {
	f, err := os.Open(path) //nolint:gosec // path is built from this package's own fixed page/theme lists, never from test input
	if err != nil {
		return nil, err
	}
	defer f.Close() //nolint:errcheck // read-only handle, nothing to flush

	return png.Decode(f)
}

// resolveContainerWebSocketURL reads the container's own CDP endpoint
// discovery document and returns the websocket URL to connect chromedp
// to.
func resolveContainerWebSocketURL(addr string) (string, error) {
	resp, err := http.Get("http://" + addr + "/json/version") //nolint:gosec,noctx // addr is the test-local container endpoint named by ONRISE_SCREENSHOT_ADDR, never external/user input
	if err != nil {
		return "", err
	}
	defer resp.Body.Close() //nolint:errcheck // read-only response, nothing to flush

	var payload struct {
		WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return "", fmt.Errorf("decode /json/version response from %s: %w", addr, err)
	}
	if payload.WebSocketDebuggerURL == "" {
		return "", fmt.Errorf("no webSocketDebuggerUrl in /json/version response from %s", addr)
	}
	return payload.WebSocketDebuggerURL, nil
}

// newContainerBrowserContext connects to the Chrome running inside a
// pinned chromedp/headless-shell container, reached through
// ONRISE_SCREENSHOT_ADDR (its remote-debugging host:port, e.g.
// "localhost:9333"). Unset, it skips unconditionally — in CI too, since
// no runner has this container unless the dedicated "screenshot" job
// starts one; see TestScreenshot's own doc comment for how to start it.
// This is deliberately different from skipOrFailIfNoChrome's CI-must-
// fail rule, which exists for a Chrome every CI runner already has.
func newContainerBrowserContext(t *testing.T) (context.Context, context.CancelFunc) {
	t.Helper()

	addr := os.Getenv("ONRISE_SCREENSHOT_ADDR")
	if addr == "" {
		t.Skip("ONRISE_SCREENSHOT_ADDR not set — set it and run inside the pinned chromedp/headless-shell container (see TestScreenshot's doc comment) to run this test for real")
	}

	wsURL, err := resolveContainerWebSocketURL(addr)
	if err != nil {
		t.Fatalf("resolve container websocket URL for %s: %v", addr, err)
	}

	allocCtx, cancelAlloc := remote.NewAllocator(context.Background(), wsURL)
	ctx, cancelCtx := chromedp.NewContext(allocCtx)
	return ctx, func() {
		cancelCtx()
		cancelAlloc()
	}
}

// TestScreenshot captures each of the 6 gallery pages x 2 themes at a
// 1440x900 viewport inside a pinned chromedp/headless-shell container,
// and compares each capture against its committed baseline PNG under
// testdata/screenshots/. It skips entirely (not fails) when
// ONRISE_SCREENSHOT_ADDR is unset, on every OS, in or out of CI.
//
// To rewrite every baseline — the only supported way to produce one CI
// will later agree with, since it must run through this exact pinned
// container, not a local/host Chrome:
//
//	docker run -d --rm --network host --name onrise-screenshot-rewrite \
//	  chromedp/headless-shell@sha256:4e0b5aa7371da0f37d5aec4287254ee074753ad220a25206332a11459ae2e0b0 \
//	  --no-sandbox --remote-debugging-address=127.0.0.1 --remote-debugging-port=9333
//	ONRISE_SCREENSHOT_ADDR=localhost:9333 \
//	  mise x go@1.27.5 -- go test ./internal/web/gallery/... -run TestScreenshot -update
//	docker stop onrise-screenshot-rewrite
//
// Re-resolve the digest first if it has aged:
// docker buildx imagetools inspect chromedp/headless-shell:latest
func TestScreenshot(t *testing.T) {
	ctx, cancel := newContainerBrowserContext(t)
	defer cancel()

	srv := httptest.NewServer(Handler())
	defer srv.Close()

	if err := chromedp.Do(ctx, chromedp.EmulateViewport(1440, 900)); err != nil {
		t.Fatalf("set viewport: %v", err)
	}

	diffDir := filepath.Join("testdata", "screenshots-diff")
	if !*update {
		// Clear any diff files a previous failing run left behind, so a
		// clean run never leaves stale artifacts, and the directory
		// does not exist at all unless this run itself finds a
		// mismatch.
		if err := os.RemoveAll(diffDir); err != nil {
			t.Fatalf("clear stale diff directory: %v", err)
		}
	}

	for _, page := range galleryPages {
		for _, theme := range galleryThemes {
			name := screenshotPageName(page) + "_" + theme
			t.Run(name, func(t *testing.T) {
				url := fmt.Sprintf("%s%s?theme=%s", srv.URL, page, theme)
				if err := chromedp.Do(ctx,
					chromedp.Navigate(url),
					// Cheap insurance for the same-origin icon-sprite
					// <use href> fetch finishing; no gallery page has
					// a CSS transition or focused input to wait out at
					// first load.
					chromedp.Sleep(100*time.Millisecond),
				); err != nil {
					t.Fatalf("navigate to %s: %v", url, err)
				}

				buf, err := chromedp.Run(ctx, chromedp.CaptureScreenshot())
				if err != nil {
					t.Fatalf("capture screenshot for %s: %v", url, err)
				}

				baselinePath := filepath.Join("testdata", "screenshots", name+".png")

				if *update {
					if err := os.MkdirAll(filepath.Dir(baselinePath), 0o755); err != nil { //nolint:gosec // baseline testdata directory, not world-writable config
						t.Fatalf("create baseline dir: %v", err)
					}
					if err := os.WriteFile(baselinePath, buf, 0o644); err != nil { //nolint:gosec // path is built from this package's own fixed page/theme lists, never from test input
						t.Fatalf("write baseline %s: %v", baselinePath, err)
					}
					t.Skip("baseline updated")
					return
				}

				actual, err := png.Decode(bytes.NewReader(buf))
				if err != nil {
					t.Fatalf("decode captured screenshot for %s: %v", url, err)
				}
				expected, err := decodePNG(baselinePath)
				if err != nil {
					t.Fatalf("read baseline %s: %v (run with -update to create it)", baselinePath, err)
				}

				ratio, diff, err := compareImages(expected, actual)
				if err != nil {
					t.Fatalf("compare %s against baseline: %v", name, err)
				}
				if ratio <= screenshotMismatchThreshold {
					return
				}

				t.Errorf("%s: %.2f%% of pixels differ (threshold %.1f%%)", name, ratio*100, screenshotMismatchThreshold*100)

				if err := os.MkdirAll(diffDir, 0o755); err != nil { //nolint:gosec // diff testdata directory, not world-writable config
					t.Fatalf("create diff dir: %v", err)
				}
				if err := os.WriteFile(filepath.Join(diffDir, name+".actual.png"), buf, 0o644); err != nil { //nolint:gosec // path is built from this package's own fixed page/theme lists, never from test input
					t.Fatalf("write actual diff image: %v", err)
				}
				expectedBytes, err := os.ReadFile(baselinePath) //nolint:gosec // path is built from this package's own fixed page/theme lists, never from test input
				if err != nil {
					t.Fatalf("re-read baseline for diff copy: %v", err)
				}
				if err := os.WriteFile(filepath.Join(diffDir, name+".expected.png"), expectedBytes, 0o644); err != nil { //nolint:gosec // path is built from this package's own fixed page/theme lists, never from test input
					t.Fatalf("write expected diff image: %v", err)
				}
				var diffBuf bytes.Buffer
				if err := png.Encode(&diffBuf, diff); err != nil {
					t.Fatalf("encode diff image: %v", err)
				}
				if err := os.WriteFile(filepath.Join(diffDir, name+".diff.png"), diffBuf.Bytes(), 0o644); err != nil { //nolint:gosec // path is built from this package's own fixed page/theme lists, never from test input
					t.Fatalf("write diff image: %v", err)
				}
			})
		}
	}
}
