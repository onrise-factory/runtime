// Package worktree creates and manages one git worktree per run,
// against a single source repository, by shelling out to the git CLI.
package worktree

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// Status is the state of a run's worktree.
type Status int

const (
	StatusMissing Status = iota // runID was never created, or its directory no longer exists
	StatusClean
	StatusDirty
)

// String returns "missing", "clean" or "dirty".
func (s Status) String() string {
	switch s {
	case StatusMissing:
		return "missing"
	case StatusClean:
		return "clean"
	case StatusDirty:
		return "dirty"
	default:
		return fmt.Sprintf("worktree.Status(%d)", int(s))
	}
}

// StatusInfo is Manager.Status's result.
type StatusInfo struct {
	Status    Status
	Changed   []string // tracked-file paths with staged or unstaged changes (empty unless Dirty)
	Untracked []string // untracked file paths, "??" entries (empty unless Dirty)
}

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
	envHome     string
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

	// envHome is resolved independently of WithRoot: it is always
	// $ONRISE_HOME (or ~/.onrise) as the environment defines it, so
	// Create can refuse a configured root that reaches the *real*
	// ONRISE_HOME's protected directories even when WithRoot points
	// somewhere else entirely.
	envHome, err := resolveRoot("")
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
		envHome:     envHome,
		worktreeDir: worktreeDir,
		logger:      o.logger,
	}, nil
}

// protectedDirs returns the scenarios/keys directories Create must
// refuse a worktree root to be inside or to contain: those under the
// configured root, and — when it differs — those under the
// environment's own ONRISE_HOME, so a WithRoot override cannot be used
// to dodge the check against the real ONRISE_HOME (see AC12).
func (m *Manager) protectedDirs() []string {
	return []string{
		filepath.Join(m.root, "scenarios"),
		filepath.Join(m.root, "keys"),
		filepath.Join(m.envHome, "scenarios"),
		filepath.Join(m.envHome, "keys"),
	}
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

	// Validate the worktree root itself (<root>/worktrees) and the run
	// directory separately: appending runID to a symlinked worktree
	// root can turn a "contains" relationship (worktrees -> root, which
	// contains scenarios/keys as siblings of runID) into one the
	// run-directory check alone would miss, since <root>/<runID> no
	// longer contains those sibling directories once runID is appended.
	// Both checks run before any git command other than the version
	// probe above.
	protected := m.protectedDirs()
	if err := validateRoot(m.worktreeDir, protected...); err != nil {
		return "", err
	}
	runRoot := filepath.Join(m.worktreeDir, runID)
	if err := validateRoot(runRoot, protected...); err != nil {
		return "", err
	}

	resolved, err := runGit(ctx, m.sourceRepo, "rev-parse", "--verify", baseRef+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("worktree: resolve base ref %s: %w", baseRef, err)
	}
	resolved = strings.TrimSpace(resolved)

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

// Status reports runID's worktree state: StatusMissing if it was never
// created or its directory is gone, else the parsed result of
// `git status --porcelain=v1 -z` run inside it.
func (m *Manager) Status(ctx context.Context, runID string) (StatusInfo, error) {
	if err := validateRunID(runID); err != nil {
		return StatusInfo{}, err
	}
	if err := checkGitVersion(ctx); err != nil {
		return StatusInfo{}, err
	}

	runRoot := filepath.Join(m.worktreeDir, runID)
	if _, err := os.Stat(runRoot); err != nil {
		if os.IsNotExist(err) {
			return StatusInfo{Status: StatusMissing}, nil
		}
		return StatusInfo{}, fmt.Errorf("worktree: stat %s: %w", runRoot, err)
	}

	out, err := runGit(ctx, runRoot, "status", "--porcelain=v1", "-z")
	if err != nil {
		return StatusInfo{}, err
	}

	changed, untracked := parsePorcelain(out)
	status := StatusClean
	if len(changed) > 0 || len(untracked) > 0 {
		status = StatusDirty
	}
	return StatusInfo{Status: status, Changed: changed, Untracked: untracked}, nil
}

// Reset runs `git reset --hard <base>` then `git clean -ffdx` inside
// runID's worktree, where <base> is the commit Create recorded for
// runID. Afterward Status(ctx, runID) reports StatusClean and the
// worktree's HEAD equals that base commit. Returns an error if runID has
// no recorded worktree.
func (m *Manager) Reset(ctx context.Context, runID string) error {
	if err := validateRunID(runID); err != nil {
		return err
	}
	if err := checkGitVersion(ctx); err != nil {
		return err
	}

	base, ok, err := readRecordedBase(m.worktreeDir, runID)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("worktree: run %s has no recorded worktree to reset", runID)
	}

	runRoot := filepath.Join(m.worktreeDir, runID)
	if _, err := runGit(ctx, runRoot, "reset", "--hard", base); err != nil {
		return err
	}
	if _, err := runGit(ctx, runRoot, "clean", "-ffdx"); err != nil {
		return err
	}
	return nil
}

// Remove deletes "<root>/worktrees/<runID>" (os.RemoveAll) and its
// recorded-base metadata, then runs `git -C sourceRepo worktree prune`.
// A runID with no recorded worktree, or whose directory is already gone,
// is not an error: Remove still runs `worktree prune` and returns nil.
func (m *Manager) Remove(ctx context.Context, runID string) error {
	if err := validateRunID(runID); err != nil {
		return err
	}

	runRoot := filepath.Join(m.worktreeDir, runID)
	if _, err := os.Stat(runRoot); err == nil {
		if err := os.RemoveAll(runRoot); err != nil {
			return fmt.Errorf("worktree: remove %s: %w", runRoot, err)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("worktree: stat %s: %w", runRoot, err)
	}

	if err := removeRecordedBase(m.worktreeDir, runID); err != nil {
		return err
	}

	if err := checkGitVersion(ctx); err != nil {
		return err
	}
	if _, err := runGit(ctx, m.sourceRepo, "worktree", "prune"); err != nil {
		return err
	}
	return nil
}

// parsePorcelain splits `git status --porcelain=v1 -z` output on its
// NUL record separator. Each record at least 3 bytes long has its XY
// status code in the first two bytes and its path starting at byte 3
// (porcelain v1's fixed-width "XY path" prefix); a record shorter than
// that is malformed or truncated and is skipped rather than indexed
// into. "??" records are untracked; every other record is a changed
// tracked file, reported under its path field — which for a rename or
// copy (X or Y == 'R' or 'C') is the new path, per git-status(1)'s -z
// format: "the field order is reversed... so that the paths are always
// in the same [position as non-rename entries]". A rename/copy record
// is followed by exactly one extra NUL-terminated field holding the
// original path, which is consumed here and discarded rather than
// mistaken for a following "XY path" record.
func parsePorcelain(output string) (changed, untracked []string) {
	records := strings.Split(output, "\x00")
	for i := 0; i < len(records); i++ {
		record := records[i]
		if len(record) < 3 {
			continue
		}
		code := record[:2]
		path := record[3:]
		if code == "??" {
			untracked = append(untracked, path)
			continue
		}
		changed = append(changed, path)
		if code[0] == 'R' || code[0] == 'C' || code[1] == 'R' || code[1] == 'C' {
			i++ // consume and discard the rename/copy's original-path field
		}
	}
	return changed, untracked
}
