package gallery

import (
	"context"
	"fmt"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/log"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

// violationCounts tallies the three signals the CSP test watches for,
// across chromedp's own event-listener goroutine and the test goroutine.
type violationCounts struct {
	mu             sync.Mutex
	failedRequests int
	consoleErrors  int
	cspViolations  int
}

func (v *violationCounts) reset() {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.failedRequests, v.consoleErrors, v.cspViolations = 0, 0, 0
}

func (v *violationCounts) snapshot() (failed, console, csp int) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.failedRequests, v.consoleErrors, v.cspViolations
}

// listenForViolations wires counts to ctx's CDP event stream. Chrome
// reports CSP violations via the Log domain (EntrySourceSecurity), not as
// console.* calls, so both are watched separately.
func listenForViolations(ctx context.Context, counts *violationCounts) error {
	return chromedp.Listen(ctx, func(ev any) {
		switch e := ev.(type) {
		case *network.EventLoadingFailed:
			counts.mu.Lock()
			counts.failedRequests++
			counts.mu.Unlock()
		case *runtime.EventConsoleAPICalled:
			if e.Type == runtime.ConsoleAPICalledTypeError {
				counts.mu.Lock()
				counts.consoleErrors++
				counts.mu.Unlock()
			}
		case *log.EventEntryAdded:
			if e.Entry != nil && e.Entry.Source == log.EntrySourceSecurity {
				counts.mu.Lock()
				counts.cspViolations++
				counts.mu.Unlock()
			}
		}
	})
}

func TestGalleryPages_NoCSPViolations(t *testing.T) {
	skipOrFailIfNoChrome(t)

	srv := httptest.NewServer(Handler())
	defer srv.Close()

	ctx, cancel := newBrowserContext(t)
	defer cancel()

	// Open the target before listening, so no early event is missed.
	if err := chromedp.Do(ctx); err != nil {
		t.Fatalf("open target: %v", err)
	}

	counts := &violationCounts{}
	if err := listenForViolations(ctx, counts); err != nil {
		t.Fatalf("listen for violations: %v", err)
	}

	pages := []string{"/", "/g/layout", "/g/status", "/g/data", "/g/run-detail", "/g/actions"}
	themes := []string{"light", "dark"}

	for _, page := range pages {
		for _, theme := range themes {
			t.Run(page+"_"+theme, func(t *testing.T) {
				counts.reset()
				url := fmt.Sprintf("%s%s?theme=%s", srv.URL, page, theme)
				if err := chromedp.Do(ctx, chromedp.Navigate(url), chromedp.Sleep(200*time.Millisecond)); err != nil {
					t.Fatalf("navigate to %s: %v", url, err)
				}

				failed, consoleErrs, cspViol := counts.snapshot()
				if failed != 0 {
					t.Errorf("%s: %d failed requests", url, failed)
				}
				if consoleErrs != 0 {
					t.Errorf("%s: %d console errors", url, consoleErrs)
				}
				if cspViol != 0 {
					t.Errorf("%s: %d CSP violations", url, cspViol)
				}
			})
		}
	}
}
