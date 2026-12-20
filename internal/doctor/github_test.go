package doctor

import (
	"context"
	"strconv"
	"testing"
)

func TestCheckGitHub(t *testing.T) {
	tests := []struct {
		name        string
		githubToken string
		ghToken     string
		ghExit      int // -1 = no gh binary on PATH
		wantLevel   Level
		wantHint    bool
	}{
		{"GITHUB_TOKEN set", "x", "", -1, OK, false},
		{"GH_TOKEN set", "", "x", -1, OK, false},
		{"gh auth status succeeds", "", "", 0, OK, false},
		{"no token and no gh", "", "", -1, FAIL, true},
		{"gh present but not logged in", "", "", 1, FAIL, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("GITHUB_TOKEN", tt.githubToken)
			t.Setenv("GH_TOKEN", tt.ghToken)
			if tt.ghExit < 0 {
				emptyPath(t)
			} else {
				installFakeBinary(t, "gh", "exit "+strconv.Itoa(tt.ghExit)+"\n")
			}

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
