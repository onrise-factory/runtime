package worktree

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// TestCreate_TwoRunsOnSameRepoInParallel proves AC10: two goroutines
// calling Create for two different runIDs against the same underlying
// repository at the same time both succeed, each with its own
// worktree — whether they share one Manager or go through two separate
// Manager values New built for the same repository and root (see
// design.md's "Orchestrator amendment"). Run with -race.
func TestCreate_TwoRunsOnSameRepoInParallel(t *testing.T) {
	t.Run("one shared Manager", func(t *testing.T) {
		repoDir, _ := initTestRepo(t)
		m, err := New(repoDir, WithRoot(t.TempDir()))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		runParallelCreateTest(t, m, m)
	})

	t.Run("two separate Manager values", func(t *testing.T) {
		repoDir, _ := initTestRepo(t)
		root := t.TempDir()
		m1, err := New(repoDir, WithRoot(root))
		if err != nil {
			t.Fatalf("New (m1): %v", err)
		}
		m2, err := New(repoDir, WithRoot(root))
		if err != nil {
			t.Fatalf("New (m2): %v", err)
		}
		runParallelCreateTest(t, m1, m2)
	})
}

type parallelCreateResult struct {
	runID  string
	commit string
	err    error
}

func runParallelCreateTest(t *testing.T, ma, mb *Manager) {
	t.Helper()
	ctx := context.Background()

	var wg sync.WaitGroup
	results := make(chan parallelCreateResult, 2)

	wg.Add(2)
	go func() {
		defer wg.Done()
		commit, err := ma.Create(ctx, "run-a", "main")
		results <- parallelCreateResult{"run-a", commit, err}
	}()
	go func() {
		defer wg.Done()
		commit, err := mb.Create(ctx, "run-b", "main")
		results <- parallelCreateResult{"run-b", commit, err}
	}()
	wg.Wait()
	close(results)

	for res := range results {
		if res.err != nil {
			t.Fatalf("Create(%s): %v", res.runID, res.err)
		}
		if len(res.commit) != 40 {
			t.Errorf("Create(%s) commit length = %d, want 40", res.runID, len(res.commit))
		}
	}

	runARoot := filepath.Join(ma.worktreeDir, "run-a")
	runBRoot := filepath.Join(mb.worktreeDir, "run-b")
	if _, err := os.Stat(runARoot); err != nil {
		t.Errorf("stat %s: %v", runARoot, err)
	}
	if _, err := os.Stat(runBRoot); err != nil {
		t.Errorf("stat %s: %v", runBRoot, err)
	}

	branchA, err := runGit(ctx, runARoot, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		t.Fatalf("rev-parse run-a: %v", err)
	}
	if strings.TrimSpace(branchA) != "onrise/run-a" {
		t.Errorf("run-a branch = %s, want onrise/run-a", strings.TrimSpace(branchA))
	}
	branchB, err := runGit(ctx, runBRoot, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		t.Fatalf("rev-parse run-b: %v", err)
	}
	if strings.TrimSpace(branchB) != "onrise/run-b" {
		t.Errorf("run-b branch = %s, want onrise/run-b", strings.TrimSpace(branchB))
	}
}
