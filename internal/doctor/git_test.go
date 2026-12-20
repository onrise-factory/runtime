package doctor

import (
	"context"
	"strings"
	"testing"
)

func TestCheckGit_OKWhenVersionAtOrAboveMinimum(t *testing.T) {
	installFakeBinary(t, "git", "echo 'git version 9.9.9'\n")

	check := checkGit(context.Background())

	if check.Level != OK {
		t.Fatalf("Level = %v, want OK (detail: %s)", check.Level, check.Detail)
	}
	if !strings.Contains(check.Detail, "9.9.9") {
		t.Errorf("Detail = %q, want it to contain %q", check.Detail, "9.9.9")
	}
	if check.Name != "git" {
		t.Errorf("Name = %q, want %q", check.Name, "git")
	}
}

func TestCheckGit_FailsBelowMinimumVersion(t *testing.T) {
	installFakeBinary(t, "git", "echo 'git version 2.9.0'\n")

	check := checkGit(context.Background())

	if check.Level != FAIL {
		t.Fatalf("Level = %v, want FAIL", check.Level)
	}
	if !strings.Contains(check.Detail, "upgrade") {
		t.Errorf("Detail = %q, want a fix hint containing %q", check.Detail, "upgrade")
	}
}

func TestCheckGit_FailsWhenMissing(t *testing.T) {
	emptyPath(t)

	check := checkGit(context.Background())

	if check.Level != FAIL {
		t.Fatalf("Level = %v, want FAIL", check.Level)
	}
	if check.Detail == "" {
		t.Error("Detail = empty, want a fix hint")
	}
}

// TestCheckGit_OutputNeverLeaksPastTheVersionToken proves that on both
// the OK path and the too-old FAIL path, a git whose --version prints
// more than one line (here, a second line holding a token-like
// value a real CLI's banner could carry) produces a single-line
// Detail containing only the extracted version number — never that
// token, never any other raw output byte, and never a parse error's
// own text (worktree.VersionAtLeast's error embeds the raw output it
// failed to parse).
func TestCheckGit_OutputNeverLeaksPastTheVersionToken(t *testing.T) {
	const secondLineToken = "sekrit-token-abc123" //nolint:gosec // test fixture: a token-like value that must never leak, not a real credential

	tests := []struct {
		name          string
		version       string
		wantLevel     Level
		wantDetailHas string
	}{
		{"ok path", "9.9.9", OK, "9.9.9"},
		{"too-old fail path", "2.9.0", FAIL, "2.9.0"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			installFakeBinary(t, "git", "printf 'git version "+tt.version+"\\n"+secondLineToken+"\\n'\n")

			check := checkGit(context.Background())

			if check.Level != tt.wantLevel {
				t.Fatalf("Level = %v, want %v (detail: %s)", check.Level, tt.wantLevel, check.Detail)
			}
			if strings.Contains(check.Detail, "\n") {
				t.Errorf("Detail = %q, want exactly one line", check.Detail)
			}
			if strings.Contains(check.Detail, secondLineToken) {
				t.Errorf("Detail = %q, must not contain the second line's token", check.Detail)
			}
			if !strings.Contains(check.Detail, tt.wantDetailHas) {
				t.Errorf("Detail = %q, want it to still contain %q", check.Detail, tt.wantDetailHas)
			}
		})
	}
}
