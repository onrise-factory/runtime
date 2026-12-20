package web_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/onrise-factory/runtime/internal/web"
)

func TestHostCheck_RejectsNonLoopbackHost(t *testing.T) {
	const port = 8080

	cases := []struct {
		name       string
		host       string
		wantStatus int
		wantNext   bool
	}{
		{"non-loopback host", "evil.example:8080", http.StatusForbidden, false},
		{"loopback IP, right port", "127.0.0.1:8080", http.StatusOK, true},
		{"localhost, right port", "localhost:8080", http.StatusOK, true},
		{"loopback IP, wrong port", "127.0.0.1:9999", http.StatusForbidden, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			nextCalled := false
			next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				nextCalled = true
				w.WriteHeader(http.StatusOK)
			})

			srv := httptest.NewServer(web.HostCheck(port)(next))
			defer srv.Close()

			req, err := http.NewRequest(http.MethodGet, srv.URL+"/", nil)
			if err != nil {
				t.Fatalf("NewRequest: %v", err)
			}
			req.Host = tc.host

			resp, err := srv.Client().Do(req)
			if err != nil {
				t.Fatalf("Do: %v", err)
			}
			defer func() { _ = resp.Body.Close() }()

			if resp.StatusCode != tc.wantStatus {
				t.Errorf("status = %d, want %d", resp.StatusCode, tc.wantStatus)
			}
			if nextCalled != tc.wantNext {
				t.Errorf("next called = %v, want %v", nextCalled, tc.wantNext)
			}
		})
	}
}
