package github

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCommitFile_WritesFileAndTrailer(t *testing.T) {
	_, cloneDir, firstCommit := setupPushFixture(t, "onrise/run-1")

	data := []byte(`{"payloadType":"test"}`)
	sha, err := CommitFile(cloneDir, "evidence/run-1/0.dsse.json", data, "chore: publish evidence", "Onrise-Evidence", "run-1/0")
	if err != nil {
		t.Fatalf("CommitFile: %v", err)
	}
	if sha == "" {
		t.Fatal("CommitFile returned empty sha")
	}
	if sha == firstCommit {
		t.Fatal("CommitFile returned the same sha as the pre-existing commit, want a new one")
	}

	written, err := os.ReadFile(filepath.Join(cloneDir, "evidence", "run-1", "0.dsse.json")) //nolint:gosec // cloneDir is this test's own setupPushFixture clone under t.TempDir()
	if err != nil {
		t.Fatalf("read committed file: %v", err)
	}
	if string(written) != string(data) {
		t.Errorf("committed file = %q, want %q", written, data)
	}

	gitShow := mustRunGit(t, cloneDir, "show", "--stat", "--format=", sha)
	if !strings.Contains(gitShow, "evidence/run-1/0.dsse.json") {
		t.Errorf("git show --stat = %q, want it to list the committed file", gitShow)
	}

	message := mustRunGit(t, cloneDir, "log", "-1", "--format=%B", sha)
	if !strings.HasSuffix(strings.TrimRight(message, "\n"), "Onrise-Evidence: run-1/0") {
		t.Errorf("commit message = %q, want it to end with %q", message, "Onrise-Evidence: run-1/0")
	}

	parent := strings.TrimSpace(mustRunGit(t, cloneDir, "rev-parse", sha+"^"))
	if parent != firstCommit {
		t.Errorf("parent of new commit = %q, want %q (the pre-existing commit)", parent, firstCommit)
	}
}

func TestHeadTrailerCommit_FindsAndMisses(t *testing.T) {
	_, cloneDir, firstCommit := setupPushFixture(t, "onrise/run-2")

	t.Run("misses on the fixture's first, unrelated commit", func(t *testing.T) {
		sha, found, err := HeadTrailerCommit(cloneDir, "Onrise-Evidence", "run-2/0")
		if err != nil {
			t.Fatalf("HeadTrailerCommit: %v", err)
		}
		if found {
			t.Errorf("found = true (sha=%q), want false on the fixture's first commit", sha)
		}
	})

	evidenceSHA, err := CommitFile(cloneDir, "evidence/run-2/0.dsse.json", []byte("{}"), "chore: publish evidence", "Onrise-Evidence", "run-2/0")
	if err != nil {
		t.Fatalf("CommitFile: %v", err)
	}

	t.Run("finds the trailer on the commit just made", func(t *testing.T) {
		sha, found, err := HeadTrailerCommit(cloneDir, "Onrise-Evidence", "run-2/0")
		if err != nil {
			t.Fatalf("HeadTrailerCommit: %v", err)
		}
		if !found {
			t.Fatal("found = false, want true")
		}
		if sha != evidenceSHA {
			t.Errorf("sha = %q, want %q", sha, evidenceSHA)
		}
	})

	t.Run("does not match a differently valued trailer", func(t *testing.T) {
		_, found, err := HeadTrailerCommit(cloneDir, "Onrise-Evidence", "run-2/1")
		if err != nil {
			t.Fatalf("HeadTrailerCommit: %v", err)
		}
		if found {
			t.Error("found = true, want false for a different trailer value")
		}
	})

	_ = firstCommit
}

func TestRemoteBranchHead_ReadsPushedSHAAndEmptyForUnknownBranch(t *testing.T) {
	_, cloneDir, firstCommit := setupPushFixture(t, "onrise/run-3")

	got, err := RemoteBranchHead(context.Background(), cloneDir, "onrise/run-3")
	if err != nil {
		t.Fatalf("RemoteBranchHead: %v", err)
	}
	if got != firstCommit {
		t.Errorf("RemoteBranchHead = %q, want %q", got, firstCommit)
	}

	got, err = RemoteBranchHead(context.Background(), cloneDir, "onrise/never-pushed")
	if err != nil {
		t.Fatalf("RemoteBranchHead: %v", err)
	}
	if got != "" {
		t.Errorf("RemoteBranchHead for an unknown branch = %q, want empty", got)
	}
}

// TestCommitFile_RejectsEscapingSymlink proves CommitFile's write is
// confined to worktreeDir: a pre-existing symlink at the run directory
// (evidence/<run>) pointing outside the worktree must never be
// followed to redirect the write there.
func TestCommitFile_RejectsEscapingSymlink(t *testing.T) {
	_, cloneDir, _ := setupPushFixture(t, "onrise/run-escape")
	outside := t.TempDir()

	if err := os.MkdirAll(filepath.Join(cloneDir, "evidence"), 0o750); err != nil {
		t.Fatalf("mkdir evidence: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(cloneDir, "evidence", "run-escape")); err != nil {
		t.Fatalf("create symlink: %v", err)
	}

	_, err := CommitFile(cloneDir, "evidence/run-escape/0.dsse.json", []byte(`{"payloadType":"test"}`), "chore: publish evidence", "Onrise-Evidence", "run-escape/0")
	if err == nil {
		t.Fatal("CommitFile through an escaping symlink: want error, got nil")
	}

	entries, err := os.ReadDir(outside)
	if err != nil {
		t.Fatalf("read symlink target: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("symlink target %s has %d entries, want 0 (nothing written through the symlink)", outside, len(entries))
	}
}

// TestCommitFile_CommitsOnlyTheEvidencePath proves the evidence commit
// never sweeps in unrelated staged changes: a file staged before
// CommitFile is called must not appear in the commit CommitFile makes.
func TestCommitFile_CommitsOnlyTheEvidencePath(t *testing.T) {
	_, cloneDir, _ := setupPushFixture(t, "onrise/run-unrelated")

	if err := os.WriteFile(filepath.Join(cloneDir, "unrelated.txt"), []byte("not evidence\n"), 0o600); err != nil {
		t.Fatalf("write unrelated.txt: %v", err)
	}
	mustRunGit(t, cloneDir, "add", "unrelated.txt")

	sha, err := CommitFile(cloneDir, "evidence/run-unrelated/0.dsse.json", []byte(`{"payloadType":"test"}`), "chore: publish evidence", "Onrise-Evidence", "run-unrelated/0")
	if err != nil {
		t.Fatalf("CommitFile: %v", err)
	}

	changed := strings.Fields(mustRunGit(t, cloneDir, "show", "--name-only", "--format=", sha))
	if len(changed) != 1 || changed[0] != "evidence/run-unrelated/0.dsse.json" {
		t.Errorf("evidence commit changed files = %v, want exactly [evidence/run-unrelated/0.dsse.json]", changed)
	}

	status := strings.TrimSpace(mustRunGit(t, cloneDir, "status", "--porcelain", "--", "unrelated.txt"))
	if status == "" {
		t.Error("unrelated.txt status is clean after the evidence commit, want it to still show as staged/uncommitted")
	}
}
