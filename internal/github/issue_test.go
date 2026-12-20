package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"testing"
)

func TestParseIssueURL_Cases(t *testing.T) {
	cases := []struct {
		name      string
		raw       string
		wantOwner string
		wantRepo  string
		wantNum   int
		wantErr   bool
	}{
		{
			name:      "valid issue URL",
			raw:       "https://github.com/acme/widget/issues/42",
			wantOwner: "acme",
			wantRepo:  "widget",
			wantNum:   42,
		},
		{
			name:    "pull request URL",
			raw:     "https://github.com/acme/widget/pull/42",
			wantErr: true,
		},
		{
			name:    "non-github.com host",
			raw:     "https://gitlab.com/acme/widget/issues/42",
			wantErr: true,
		},
		{
			name:    "malformed URL",
			raw:     "not a url",
			wantErr: true,
		},
		{
			name:    "http scheme instead of https",
			raw:     "http://github.com/acme/widget/issues/42",
			wantErr: true,
		},
		{
			name:    "trailing slash",
			raw:     "https://github.com/acme/widget/issues/42/",
			wantErr: true,
		},
		{
			name:    "query string",
			raw:     "https://github.com/acme/widget/issues/42?tab=comments",
			wantErr: true,
		},
		{
			name:    "fragment",
			raw:     "https://github.com/acme/widget/issues/42#issuecomment-1",
			wantErr: true,
		},
		{
			name:    "extra path segment",
			raw:     "https://github.com/acme/widget/issues/42/comments",
			wantErr: true,
		},
		{
			name:    "zero issue number",
			raw:     "https://github.com/acme/widget/issues/0",
			wantErr: true,
		},
		{
			name:    "negative issue number",
			raw:     "https://github.com/acme/widget/issues/-1",
			wantErr: true,
		},
		{
			name:    "non-numeric issue number",
			raw:     "https://github.com/acme/widget/issues/abc",
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			owner, repo, number, err := ParseIssueURL(tc.raw)

			if tc.wantErr {
				if err == nil {
					t.Fatalf("ParseIssueURL(%q) returned nil error, want one satisfying errors.Is(err, ErrInvalidIssueURL)", tc.raw)
				}
				if !errors.Is(err, ErrInvalidIssueURL) {
					t.Fatalf("ParseIssueURL(%q) error = %v, want errors.Is(err, ErrInvalidIssueURL)", tc.raw, err)
				}
				return
			}

			if err != nil {
				t.Fatalf("ParseIssueURL(%q) unexpected error: %v", tc.raw, err)
			}
			if owner != tc.wantOwner || repo != tc.wantRepo || number != tc.wantNum {
				t.Fatalf("ParseIssueURL(%q) = (%q, %q, %d), want (%q, %q, %d)",
					tc.raw, owner, repo, number, tc.wantOwner, tc.wantRepo, tc.wantNum)
			}
		})
	}
}

func TestGetIssue_ParsesResponse(t *testing.T) {
	srv := newFakeServer(t)
	srv.SetHandler(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/widget/issues/42" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{
			"number": 42,
			"title": "Widgets are broken",
			"body": "Steps to reproduce...",
			"state": "open",
			"html_url": "https://github.com/acme/widget/issues/42"
		}`)
	})
	c := newTestClient(t, srv)

	issue, err := c.GetIssue(context.Background(), "acme", "widget", 42)
	if err != nil {
		t.Fatalf("GetIssue() unexpected error: %v", err)
	}

	want := Issue{
		Owner:   "acme",
		Repo:    "widget",
		Number:  42,
		Title:   "Widgets are broken",
		Body:    "Steps to reproduce...",
		State:   "open",
		HTMLURL: "https://github.com/acme/widget/issues/42",
	}
	if !reflect.DeepEqual(issue, want) {
		t.Fatalf("GetIssue() = %+v, want %+v", issue, want)
	}
}
