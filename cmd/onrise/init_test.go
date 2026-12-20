package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func initGitRepo(t *testing.T, dir string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	run := func(args ...string) {
		cmd := exec.Command("git", args...) //nolint:gosec // test-only: fixed args, dir is t.TempDir()
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-q")
}

func setOrigin(t *testing.T, dir, url string) {
	t.Helper()
	cmd := exec.Command("git", "remote", "add", "origin", url) //nolint:gosec // test-only: fixed args, dir/url come from the test table
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git remote add: %v\n%s", err, out)
	}
}

func TestRun_Init_RepositoriesFromOrigin(t *testing.T) {
	tests := []struct {
		name      string
		originURL string
		noOrigin  bool
		wantOwner string
		wantName  string
		wantOK    bool
	}{
		{name: "SSHWithGit", originURL: "git@github.com:acme/repo.git", wantOwner: "acme", wantName: "repo", wantOK: true},
		{name: "SSHWithoutGit", originURL: "git@github.com:acme/repo", wantOwner: "acme", wantName: "repo", wantOK: true},
		{name: "HTTPSWithGit", originURL: "https://github.com/acme/repo.git", wantOwner: "acme", wantName: "repo", wantOK: true},
		{name: "HTTPSWithoutGit", originURL: "https://github.com/acme/repo", wantOwner: "acme", wantName: "repo", wantOK: true},
		{name: "NoOrigin", noOrigin: true, wantOK: false},
		{name: "NonGitHubHost", originURL: "git@gitlab.com:acme/repo.git", wantOK: false},
		{name: "InvalidOwnerCharacters", originURL: "git@github.com:ac me/repo.git", wantOK: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			initGitRepo(t, dir)
			if !tt.noOrigin {
				setOrigin(t, dir, tt.originURL)
			}

			owner, name, ok := repoFromOrigin(dir)
			if ok != tt.wantOK {
				t.Fatalf("ok = %v, want %v (owner=%q name=%q)", ok, tt.wantOK, owner, name)
			}
			if ok && (owner != tt.wantOwner || name != tt.wantName) {
				t.Errorf("owner, name = %q, %q, want %q, %q", owner, name, tt.wantOwner, tt.wantName)
			}
		})
	}
}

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
