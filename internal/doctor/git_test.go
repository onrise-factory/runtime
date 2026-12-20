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

// TestCheckGit_MultiLineVersionOutputIsSanitized proves a git whose
// --version prints more than one line still produces a single-line
// Detail, and that nothing past the first line (here, a token-like
// value a real CLI's banner could carry) ever reaches it.
func TestCheckGit_MultiLineVersionOutputIsSanitized(t *testing.T) {
	const secondLineToken = "sekrit-token-abc123" //nolint:gosec // test fixture: a token-like value that must never leak, not a real credential
	installFakeBinary(t, "git", "printf 'git version 9.9.9\\n"+secondLineToken+"\\n'\n")

	check := checkGit(context.Background())

	if check.Level != OK {
		t.Fatalf("Level = %v, want OK (detail: %s)", check.Level, check.Detail)
	}
	if strings.Contains(check.Detail, "\n") {
		t.Errorf("Detail = %q, want exactly one line", check.Detail)
	}
	if strings.Contains(check.Detail, secondLineToken) {
		t.Errorf("Detail = %q, must not contain the second line's token", check.Detail)
	}
	if !strings.Contains(check.Detail, "9.9.9") {
		t.Errorf("Detail = %q, want it to still contain the version from the first line", check.Detail)
	}
}
