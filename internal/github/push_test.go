package github

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// mustRunGit runs git with args, in dir if non-empty, failing the test on
// any error.
func mustRunGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...) //nolint:gosec // args are this test's own fixed literals
	if dir != "" {
		cmd.Dir = dir
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v (dir=%q) failed: %v\n%s", args, dir, err, out)
	}
	return string(out)
}

// setupPushFixture creates a bare repository and a clone of it with
// "origin" pointed at the bare repo, both on branch, with one commit
// already pushed. It returns the bare repo's path, the clone's path, and
// that first commit's hash.
func setupPushFixture(t *testing.T, branch string) (bareDir, cloneDir, firstCommit string) {
	t.Helper()
	bareDir = filepath.Join(t.TempDir(), "bare.git")
	mustRunGit(t, "", "init", "--bare", "-b", branch, bareDir)

	cloneDir = t.TempDir()
	mustRunGit(t, "", "init", "-b", branch, cloneDir)
	mustRunGit(t, cloneDir, "config", "user.email", "test@example.com")
	mustRunGit(t, cloneDir, "config", "user.name", "Test")
	mustRunGit(t, cloneDir, "remote", "add", "origin", bareDir)
	if err := os.WriteFile(filepath.Join(cloneDir, "file.txt"), []byte("one\n"), 0o600); err != nil {
		t.Fatalf("write file.txt: %v", err)
	}
	mustRunGit(t, cloneDir, "add", "file.txt")
	mustRunGit(t, cloneDir, "commit", "-m", "initial")
	mustRunGit(t, cloneDir, "push", "origin", branch)
	firstCommit = strings.TrimSpace(mustRunGit(t, cloneDir, "rev-parse", "HEAD"))
	return bareDir, cloneDir, firstCommit
}

// advanceRemote clones bareDir fresh, commits a change and pushes it, so
// bareDir's branch tip moves out from under any other clone that is still
// at an earlier commit. It returns the new tip's hash.
func advanceRemote(t *testing.T, bareDir, branch string) string {
	t.Helper()
	other := t.TempDir()
	mustRunGit(t, "", "clone", "--branch", branch, bareDir, other)
	mustRunGit(t, other, "config", "user.email", "test@example.com")
	mustRunGit(t, other, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(other, "file.txt"), []byte("two\n"), 0o600); err != nil {
		t.Fatalf("write file.txt: %v", err)
	}
	mustRunGit(t, other, "commit", "-am", "second")
	mustRunGit(t, other, "push", "origin", branch)
	return strings.TrimSpace(mustRunGit(t, other, "rev-parse", "HEAD"))
}

// remoteTip returns bareDir's current tip of branch.
func remoteTip(t *testing.T, bareDir, branch string) string {
	t.Helper()
	return strings.TrimSpace(mustRunGit(t, bareDir, "rev-parse", branch))
}

func TestPush_NonFastForward_FailsWithoutForce(t *testing.T) {
	bareDir, cloneDir, _ := setupPushFixture(t, "feature/foo")
	newTip := advanceRemote(t, bareDir, "feature/foo")

	c := &Client{token: "test-token"}
	err := c.Push(context.Background(), cloneDir, "feature/foo", "")
	if err == nil {
		t.Fatal("Push() returned nil error, want one wrapping ErrPushRejected")
	}
	if !errors.Is(err, ErrPushRejected) {
		t.Fatalf("Push() error = %v, want errors.Is(err, ErrPushRejected)", err)
	}
	if got := remoteTip(t, bareDir, "feature/foo"); got != newTip {
		t.Fatalf("remote tip = %q, want unchanged %q", got, newTip)
	}
}

func TestPush_OnriseBranch_ForceWithLease(t *testing.T) {
	t.Run("stale expected commit is rejected", func(t *testing.T) {
		bareDir, cloneDir, firstCommit := setupPushFixture(t, "onrise/run-1")
		newTip := advanceRemote(t, bareDir, "onrise/run-1")

		c := &Client{token: "test-token"}
		err := c.Push(context.Background(), cloneDir, "onrise/run-1", firstCommit)
		if err == nil {
			t.Fatal("Push() returned nil error, want one wrapping ErrPushRejected")
		}
		if !errors.Is(err, ErrPushRejected) {
			t.Fatalf("Push() error = %v, want errors.Is(err, ErrPushRejected)", err)
		}
		if got := remoteTip(t, bareDir, "onrise/run-1"); got != newTip {
			t.Fatalf("remote tip = %q, want unchanged %q", got, newTip)
		}
	})

	t.Run("current expected commit succeeds and forces", func(t *testing.T) {
		bareDir, cloneDir, _ := setupPushFixture(t, "onrise/run-2")
		newTip := advanceRemote(t, bareDir, "onrise/run-2")

		// The clone is still at firstCommit, so a further local commit
		// diverges from the remote's new tip: a plain push would be a
		// non-fast-forward, exactly what --force-with-lease must override.
		if err := os.WriteFile(filepath.Join(cloneDir, "file.txt"), []byte("three\n"), 0o600); err != nil {
			t.Fatalf("write file.txt: %v", err)
		}
		mustRunGit(t, cloneDir, "commit", "-am", "local change")
		localTip := strings.TrimSpace(mustRunGit(t, cloneDir, "rev-parse", "HEAD"))

		c := &Client{token: "test-token"}
		if err := c.Push(context.Background(), cloneDir, "onrise/run-2", newTip); err != nil {
			t.Fatalf("Push() unexpected error: %v", err)
		}
		if got := remoteTip(t, bareDir, "onrise/run-2"); got != localTip {
			t.Fatalf("remote tip = %q, want %q", got, localTip)
		}
	})
}

func TestPush_ConfigUnchanged(t *testing.T) {
	_, cloneDir, _ := setupPushFixture(t, "feature/bar")

	configPath := filepath.Join(cloneDir, ".git", "config")
	before, err := os.ReadFile(configPath) //nolint:gosec // configPath is this test's own t.TempDir()-rooted fixture path
	if err != nil {
		t.Fatalf("read .git/config before push: %v", err)
	}

	c := &Client{token: "test-token"}
	if err := c.Push(context.Background(), cloneDir, "feature/bar", ""); err != nil {
		t.Fatalf("Push() unexpected error: %v", err)
	}

	after, err := os.ReadFile(configPath) //nolint:gosec // configPath is this test's own t.TempDir()-rooted fixture path
	if err != nil {
		t.Fatalf("read .git/config after push: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Fatalf(".git/config changed after Push():\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

func TestPush_RespectsTimeBound(t *testing.T) {
	dir := t.TempDir()
	gitPath := filepath.Join(dir, "git")
	script := "#!/bin/sh\nexec sleep 5\n"
	if err := os.WriteFile(gitPath, []byte(script), 0o755); err != nil { //nolint:gosec // test fixture executable; 0o755 is required so exec can run it
		t.Fatalf("write fake git: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	original := pushTimeout
	pushTimeout = 100 * time.Millisecond
	t.Cleanup(func() { pushTimeout = original })

	c := &Client{token: "test-token"}
	start := time.Now()
	err := c.Push(context.Background(), t.TempDir(), "feature/slow", "")
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("Push() returned nil error, want one from the bounded subprocess being killed")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Push() error = %v, want errors.Is(err, context.DeadlineExceeded)", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("Push() took %v, want it bounded well under the fake git's 5s sleep", elapsed)
	}
}
