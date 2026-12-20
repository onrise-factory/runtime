package github

import (
	"context"
	"errors"
	"testing"
)

func TestResolveToken_Precedence(t *testing.T) {
	ghOK := func(context.Context) (string, error) { return "gh-token", nil }
	ghEmpty := func(context.Context) (string, error) { return "", errors.New("gh: not logged in") }

	cases := []struct {
		name        string
		githubToken string
		ghToken     string
		ghAuth      func(context.Context) (string, error)
		wantToken   string
		wantErr     bool
	}{
		{
			name:        "all empty, gh auth token succeeds",
			githubToken: "",
			ghToken:     "",
			ghAuth:      ghOK,
			wantToken:   "gh-token",
		},
		{
			name:        "all empty, gh auth token fails",
			githubToken: "",
			ghToken:     "",
			ghAuth:      ghEmpty,
			wantErr:     true,
		},
		{
			name:        "GITHUB_TOKEN alone",
			githubToken: "github-token",
			ghToken:     "",
			ghAuth:      ghEmpty,
			wantToken:   "github-token",
		},
		{ //nolint:gosec // test fixture literal, not a real credential
			name:        "GH_TOKEN alone",
			githubToken: "",
			ghToken:     "gh-env-token",
			ghAuth:      ghEmpty,
			wantToken:   "gh-env-token",
		},
		{ //nolint:gosec // test fixture literal, not a real credential
			name:        "both set, GITHUB_TOKEN wins",
			githubToken: "github-token",
			ghToken:     "gh-env-token",
			ghAuth:      ghEmpty,
			wantToken:   "github-token",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GITHUB_TOKEN", tc.githubToken)
			t.Setenv("GH_TOKEN", tc.ghToken)

			token, err := resolveToken(context.Background(), tc.ghAuth)

			if tc.wantErr {
				if err == nil {
					t.Fatalf("resolveToken() returned nil error, want one satisfying errors.Is(err, ErrNoToken)")
				}
				if !errors.Is(err, ErrNoToken) {
					t.Fatalf("resolveToken() error = %v, want errors.Is(err, ErrNoToken)", err)
				}
				return
			}

			if err != nil {
				t.Fatalf("resolveToken() unexpected error: %v", err)
			}
			if token != tc.wantToken {
				t.Fatalf("resolveToken() = %q, want %q", token, tc.wantToken)
			}
		})
	}
}
