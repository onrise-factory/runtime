package worktree

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestCheckGitVersion_RejectsOlderGit(t *testing.T) {
	fakeGitOldVersion(t, "2.9.0")

	err := CheckGitVersion(context.Background())
	if err == nil {
		t.Fatal("CheckGitVersion: want error, got nil")
	}
	if !errors.Is(err, ErrGitVersionTooOld) {
		t.Errorf("CheckGitVersion error = %v, want errors.Is(err, ErrGitVersionTooOld)", err)
	}
	if !strings.Contains(err.Error(), "2.9.0") {
		t.Errorf("CheckGitVersion error %q does not contain installed version %q", err.Error(), "2.9.0")
	}
	if !strings.Contains(err.Error(), MinGitVersion) {
		t.Errorf("CheckGitVersion error %q does not contain MinGitVersion %q", err.Error(), MinGitVersion)
	}
}

func TestCheckGitVersion_AcceptsCurrentGit(t *testing.T) {
	if err := CheckGitVersion(context.Background()); err != nil {
		t.Fatalf("CheckGitVersion with real installed git: %v", err)
	}
}
