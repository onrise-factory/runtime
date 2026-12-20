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
