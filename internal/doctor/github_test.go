package doctor

import (
	"context"
	"testing"
)

func TestCheckGitHub(t *testing.T) {
	tests := []struct {
		name      string
		setup     func(t *testing.T)
		wantLevel Level
		wantHint  bool
	}{
		{
			name: "GITHUB_TOKEN set",
			setup: func(t *testing.T) {
				t.Setenv("GITHUB_TOKEN", "x")
				t.Setenv("GH_TOKEN", "")
				emptyPath(t)
			},
			wantLevel: OK,
		},
		{
			name: "GH_TOKEN set",
			setup: func(t *testing.T) {
				t.Setenv("GITHUB_TOKEN", "")
				t.Setenv("GH_TOKEN", "x")
				emptyPath(t)
			},
			wantLevel: OK,
		},
		{
			name: "gh auth status succeeds",
			setup: func(t *testing.T) {
				t.Setenv("GITHUB_TOKEN", "")
				t.Setenv("GH_TOKEN", "")
				installFakeBinary(t, "gh", "exit 0\n")
			},
			wantLevel: OK,
		},
		{
			name: "no token and no gh",
			setup: func(t *testing.T) {
				t.Setenv("GITHUB_TOKEN", "")
				t.Setenv("GH_TOKEN", "")
				emptyPath(t)
			},
			wantLevel: FAIL,
			wantHint:  true,
		},
		{
			name: "gh present but not logged in",
			setup: func(t *testing.T) {
				t.Setenv("GITHUB_TOKEN", "")
				t.Setenv("GH_TOKEN", "")
				installFakeBinary(t, "gh", "exit 1\n")
			},
			wantLevel: FAIL,
			wantHint:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.setup(t)

			check := checkGitHub(context.Background())

			if check.Level != tt.wantLevel {
				t.Errorf("Level = %v, want %v (detail: %s)", check.Level, tt.wantLevel, check.Detail)
			}
			if tt.wantHint && check.Detail == "" {
				t.Error("Detail = empty, want a fix hint")
			}
			if check.Name != "github" {
				t.Errorf("Name = %q, want %q", check.Name, "github")
			}
		})
	}
}
