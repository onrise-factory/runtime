// Package worktree creates and manages one git worktree per run,
// against a single source repository, by shelling out to the git CLI.
package worktree

import (
	"log/slog"
	"path/filepath"
)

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
