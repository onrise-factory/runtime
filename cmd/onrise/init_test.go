package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFindGitRoot_WalksUpToDotGit(t *testing.T) {
	base := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "a", "b", "c"), 0o750); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.Mkdir(filepath.Join(base, "a", ".git"), 0o750); err != nil {
		t.Fatalf("Mkdir .git: %v", err)
	}

	root, found, err := findGitRoot(filepath.Join(base, "a", "b", "c"))
	if err != nil {
		t.Fatalf("findGitRoot: %v", err)
	}
	if !found {
		t.Fatal("found = false, want true")
	}
	wantRoot, err := filepath.Abs(filepath.Join(base, "a"))
	if err != nil {
		t.Fatalf("Abs: %v", err)
	}
	if root != wantRoot {
		t.Errorf("root = %q, want %q", root, wantRoot)
	}
}

func TestFindGitRoot_WalksUpToDotGitFile(t *testing.T) {
	base := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "a", "b", "c"), 0o750); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(base, "a", ".git"), []byte("gitdir: ../somewhere\n"), 0o600); err != nil {
		t.Fatalf("WriteFile .git: %v", err)
	}

	root, found, err := findGitRoot(filepath.Join(base, "a", "b", "c"))
	if err != nil {
		t.Fatalf("findGitRoot: %v", err)
	}
	if !found {
		t.Fatal("found = false, want true")
	}
	wantRoot, err := filepath.Abs(filepath.Join(base, "a"))
	if err != nil {
		t.Fatalf("Abs: %v", err)
	}
	if root != wantRoot {
		t.Errorf("root = %q, want %q", root, wantRoot)
	}
}

func TestFindGitRoot_NoGitReturnsFalse(t *testing.T) {
	dir := t.TempDir()

	root, found, err := findGitRoot(dir)
	if err != nil {
		t.Fatalf("findGitRoot: %v", err)
	}
	if found {
		t.Fatal("found = true, want false")
	}
	if root != "" {
		t.Errorf("root = %q, want empty", root)
	}
}
