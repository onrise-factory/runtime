package gallery

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestPage_HtmxConfigPrecedesHtmxScript proves AC7's htmx settings are
// actually effective: the htmx-config meta tag must sit inside the
// rendered page's own <head>, before the vendored htmx script tag loads,
// since htmx reads this meta at startup.
func TestPage_HtmxConfigPrecedesHtmxScript(t *testing.T) {
	srv := httptest.NewServer(Handler())
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/") //nolint:gosec,noctx // srv.URL is a loopback test server, not external input
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	got := string(body)

	head := strings.Index(got, "<head")
	headEnd := strings.Index(got, "</head>")
	meta := strings.Index(got, `name="htmx-config"`)
	script := strings.Index(got, "vendor/htmx/htmx.min.js")

	if head == -1 || headEnd == -1 {
		t.Fatalf("page has no <head>...</head>, got: %s", got)
	}
	if meta == -1 {
		t.Fatalf("page <head> is missing the htmx-config meta tag, got: %s", got)
	}
	if script == -1 {
		t.Fatalf("page <head> is missing the vendored htmx script, got: %s", got)
	}
	if head >= meta || meta >= script || script >= headEnd {
		t.Errorf("want <head> (%d) < htmx-config meta (%d) < htmx script (%d) < </head> (%d), got: %s", head, meta, script, headEnd, got)
	}
}
