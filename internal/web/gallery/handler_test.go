package gallery

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestGalleryHandler_ServesIndexAndGroups(t *testing.T) {
	srv := httptest.NewServer(Handler())
	defer srv.Close()

	paths := []string{"/", "/g/layout", "/g/status", "/static/app.css"}
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			resp, err := http.Get(srv.URL + path) //nolint:gosec,noctx // srv.URL is a loopback test server, not external input
			if err != nil {
				t.Fatalf("GET %s: %v", path, err)
			}
			defer func() { _ = resp.Body.Close() }()

			if resp.StatusCode != http.StatusOK {
				t.Errorf("GET %s: status = %d, want 200", path, resp.StatusCode)
			}
			if got := resp.Header.Get("Content-Security-Policy"); got != "default-src 'self'" {
				t.Errorf("GET %s: Content-Security-Policy = %q, want \"default-src 'self'\"", path, got)
			}
		})
	}
}
