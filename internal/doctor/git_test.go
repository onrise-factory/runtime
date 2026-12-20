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
