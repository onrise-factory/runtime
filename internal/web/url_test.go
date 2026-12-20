package web_test

import (
	"fmt"
	"net/url"
	"testing"

	"github.com/onrise-factory/runtime/internal/web"
)

func TestBuildUIURL_ReturnsLoopbackURLWithTokenQueryParam(t *testing.T) {
	cases := []struct {
		name  string
		port  int
		token string
	}{
		{"typical hex token", 8080, "deadbeefcafef00d"},
		{"token needing escaping (space)", 9000, "a token with spaces"},
		{"token needing escaping (ampersand)", 3000, "a&b=c"},
		{"empty token", 1234, ""},
		{"high port", 65535, "sometoken"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := web.BuildUIURL(tc.port, tc.token)

			parsed, err := url.Parse(got)
			if err != nil {
				t.Fatalf("url.Parse(%q): %v", got, err)
			}

			if parsed.Scheme != "http" {
				t.Errorf("Scheme = %q, want %q", parsed.Scheme, "http")
			}
			wantHost := fmt.Sprintf("127.0.0.1:%d", tc.port)
			if parsed.Host != wantHost {
				t.Errorf("Host = %q, want %q", parsed.Host, wantHost)
			}
			if parsed.Path != "/" {
				t.Errorf("Path = %q, want %q", parsed.Path, "/")
			}
			if got := parsed.Query().Get(web.TokenQueryParam); got != tc.token {
				t.Errorf("query param %q = %q, want %q", web.TokenQueryParam, got, tc.token)
			}
		})
	}
}
