package github

import (
	"errors"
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
