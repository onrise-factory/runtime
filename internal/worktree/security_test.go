package worktree

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestValidateRunID_Table(t *testing.T) {
	cases := []struct {
		name    string
		runID   string
		wantErr bool
	}{
		{"simple", "run-1", false},
		{"single-char", "a", false},
		{"mixed-charset", "abc_123.x", false},
		{"empty", "", true},
		{"parent-traversal", "../x", true},
		{"path-separator", "a/b", true},
		{"leading-dot", ".hidden", true},
		{"embedded-dotdot", "a..b", true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateRunID(tc.runID)
			if tc.wantErr {
				if !errors.Is(err, ErrInvalidRunID) {
					t.Errorf("validateRunID(%q) = %v, want errors.Is(err, ErrInvalidRunID)", tc.runID, err)
				}
				return
			}
			if err != nil {
				t.Errorf("validateRunID(%q) = %v, want nil", tc.runID, err)
			}
		})
	}
}

func TestValidateRoot_RejectsInsideScenarios(t *testing.T) {
	home := t.TempDir()
	scenariosDir := filepath.Join(home, "scenarios")
	keysDir := filepath.Join(home, "keys")
	if err := os.MkdirAll(scenariosDir, 0o700); err != nil {
		t.Fatalf("mkdir scenarios: %v", err)
	}
	if err := os.MkdirAll(keysDir, 0o700); err != nil {
		t.Fatalf("mkdir keys: %v", err)
	}

	err := validateRoot(filepath.Join(scenariosDir, "x"), scenariosDir, keysDir)
	if !errors.Is(err, ErrUnsafeRoot) {
		t.Errorf("validateRoot(inside scenarios) = %v, want errors.Is(err, ErrUnsafeRoot)", err)
	}
}

func TestValidateRoot_Table(t *testing.T) {
	home := t.TempDir()
	scenariosDir := filepath.Join(home, "scenarios")
	keysDir := filepath.Join(home, "keys")
	if err := os.MkdirAll(scenariosDir, 0o700); err != nil {
		t.Fatalf("mkdir scenarios: %v", err)
	}
	if err := os.MkdirAll(keysDir, 0o700); err != nil {
		t.Fatalf("mkdir keys: %v", err)
	}
	linkToScenarios := filepath.Join(home, "link")
	if err := os.Symlink(scenariosDir, linkToScenarios); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	cases := []struct {
		name    string
		root    string
		wantErr bool
	}{
		{"inside keys", filepath.Join(keysDir, "x"), true},
		{"root is ONRISE_HOME itself, contains both", home, true},
		{"symlink into scenarios", filepath.Join(linkToScenarios, "x"), true},
		{"valid root", filepath.Join(home, "worktrees", "run-1"), false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateRoot(tc.root, scenariosDir, keysDir)
			if tc.wantErr {
				if !errors.Is(err, ErrUnsafeRoot) {
					t.Errorf("validateRoot(%q) = %v, want errors.Is(err, ErrUnsafeRoot)", tc.root, err)
				}
				return
			}
			if err != nil {
				t.Errorf("validateRoot(%q) = %v, want nil", tc.root, err)
			}
		})
	}
}
