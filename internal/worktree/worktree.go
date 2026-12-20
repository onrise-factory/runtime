// Package worktree creates and manages one git worktree per run,
// against a single source repository, by shelling out to the git CLI.
package worktree

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
)

// ErrBaseMismatch is wrapped into Create's error when runID already has
// a recorded worktree created from a different base commit.
var ErrBaseMismatch = errors.New("worktree: run already has a worktree created from a different base commit")

// createLocks serializes Create's resolve -> compare -> worktree add ->
// rev-parse -> write-metadata sequence per source repository, keyed by
// the cleaned, symlink-resolved absolute path of that repository so the
// guarantee holds across separate Manager values built for the same
// repository and root, not only within one Manager (see design.md's
// "Orchestrator amendment").
var createLocks sync.Map // map[string]*sync.Mutex

func repoLock(sourceRepo string) *sync.Mutex {
	key := sourceRepo
	if abs, err := filepath.Abs(key); err == nil {
		key = abs
	}
	if resolved, err := filepath.EvalSymlinks(key); err == nil {
		key = resolved
	}
	actual, _ := createLocks.LoadOrStore(key, &sync.Mutex{})
	return actual.(*sync.Mutex)
}

type options struct {
	root   string
	logger *slog.Logger
}

// Option configures New.
type Option func(*options)

// WithRoot overrides the directory New uses instead of resolving
// ONRISE_HOME (env var) or ~/.onrise (default); worktrees are created
// under "<root>/worktrees/<runID>". Tests pass a t.TempDir().
func WithRoot(dir string) Option {
	return func(o *options) { o.root = dir }
}

// WithLogger sets the *slog.Logger New uses for its one possible
// permission-tightening warning (same contract as internal/blob/fs's
// WithLogger). Default: slog.Default().
func WithLogger(logger *slog.Logger) Option {
	return func(o *options) { o.logger = logger }
}

// Manager creates and manages one git worktree per run against a single
// source repository.
type Manager struct {
	sourceRepo  string
	root        string
	worktreeDir string
	logger      *slog.Logger
}

// New resolves the ONRISE_HOME root (WithRoot, else $ONRISE_HOME, else
// ~/.onrise), creates "<root>/worktrees" at mode 0700 if missing or
// tightens a wider existing directory to 0700 with one warning, and
// returns a Manager bound to sourceRepo (an existing git repository's
// working directory or bare path; not validated by New itself — the
// first git command any method runs against it will fail clearly if it
// is not a repository). New does not shell out to git and does not
// check the installed git version; that check happens per call, in each
// exported method.
func New(sourceRepo string, opts ...Option) (*Manager, error) {
	o := options{logger: slog.Default()}
	for _, opt := range opts {
		opt(&o)
	}

	root, err := resolveRoot(o.root)
	if err != nil {
		return nil, err
	}

	worktreeDir := filepath.Join(root, "worktrees")
	if err := ensureDir(worktreeDir, o.logger); err != nil {
		return nil, err
	}

	return &Manager{
		sourceRepo:  sourceRepo,
		root:        root,
		worktreeDir: worktreeDir,
		logger:      o.logger,
	}, nil
}

// Create makes "<root>/worktrees/<runID>" a git worktree on branch
// "onrise/<runID>", checked out from baseRef, and returns the
// 40-character commit baseRef resolved to at call time.
//
// Idempotent: if runID already has a recorded worktree, Create resolves
// baseRef again and compares it to the commit recorded at the first
// Create. An equal commit returns the existing worktree's path and that
// commit without running `git worktree add` again. A different commit
// returns an error wrapping ErrBaseMismatch and leaves the existing
// worktree untouched — no git command runs in that case either.
func (m *Manager) Create(ctx context.Context, runID, baseRef string) (string, error) {
	if err := validateRunID(runID); err != nil {
		return "", err
	}
	if err := checkGitVersion(ctx); err != nil {
		return "", err
	}

	resolved, err := runGit(ctx, m.sourceRepo, "rev-parse", "--verify", baseRef+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("worktree: resolve base ref %s: %w", baseRef, err)
	}
	resolved = strings.TrimSpace(resolved)

	runRoot := filepath.Join(m.worktreeDir, runID)
	if err := validateRoot(runRoot, filepath.Join(m.root, "scenarios"), filepath.Join(m.root, "keys")); err != nil {
		return "", err
	}

	lock := repoLock(m.sourceRepo)
	lock.Lock()
	defer lock.Unlock()

	existing, ok, err := readRecordedBase(m.worktreeDir, runID)
	if err != nil {
		return "", err
	}
	if ok {
		if existing == resolved {
			return existing, nil
		}
		return "", fmt.Errorf("worktree: run %s has a worktree from %s, requested base resolves to %s: %w", runID, existing, resolved, ErrBaseMismatch)
	}

	if _, err := runGit(ctx, m.sourceRepo, "worktree", "add", runRoot, "-b", "onrise/"+runID, baseRef); err != nil {
		return "", err
	}

	head, err := runGit(ctx, runRoot, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	head = strings.TrimSpace(head)

	if err := writeRecordedBase(m.worktreeDir, runID, head); err != nil {
		return "", err
	}

	return head, nil
}
