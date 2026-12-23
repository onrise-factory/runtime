// Package scenario reads a holdout suite from ONRISE_HOME, runs its
// cases in a disposable git worktree checked out at a caller-given
// commit, and scores the result against the suite's or stage's
// threshold (CSFS §8). Nothing here ever touches the agent's own
// worktree or transcript.
//
// A case's command runs with the user's own rights. This package
// detects only a direct replacement or removal of the holdout
// worktree or the output directory at its own path, and returns an
// error instead of a score rather than trust that nothing changed.
// Any other way the command could relocate those directories' files
// — through a parent directory, say — or copy them out elsewhere
// first, goes undetected; stopping that needs a sandbox placed
// around the command itself, which this package does not provide.
package scenario

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/onrise-factory/runtime/internal/gate"
)

// DefaultCaseTimeout is the case timeout Evaluate uses when the
// caller's Params.CaseTimeout is zero.
const DefaultCaseTimeout = 10 * time.Minute

// ErrInvalidName is wrapped into the error Evaluate returns when a
// factory, suite, case, run or attempt name is empty, ".", "..",
// contains a path separator or a control character, or a disallowed
// symlink is found at or below the directory that name leads to.
var ErrInvalidName = errors.New("scenario: invalid name or disallowed symlink")

// Params names one evaluation. Every string field is validated
// before any filesystem or git access.
type Params struct {
	// Factory and Suite locate the suite under
	// ONRISE_HOME/scenarios/<Factory>/<Suite>/.
	Factory string
	Suite   string

	// Run and Attempt locate this call's disposable worktree and its
	// case output. Attempt's worktree path must not already exist.
	Run     string
	Attempt string

	// Commit is the commit-ish to check out and grade, resolved once
	// and verified against the worktree's actual HEAD.
	Commit string

	// Threshold is the stage's minSatisfaction; nil uses the suite's
	// own. A non-nil pointer to 0.0 still counts as set — pass
	// non-nil exactly when csfs.Holdout.HasMinSatisfaction is true.
	Threshold *float64

	// CaseTimeout bounds each case's command. Zero means
	// DefaultCaseTimeout; negative is an error.
	CaseTimeout time.Duration
}

// CaseResult is one case's observed outcome.
type CaseResult struct {
	ID       string
	Passed   bool
	ExitCode int
	Duration time.Duration
}

// Result is the full outcome of one Evaluate call. A non-nil error
// always means no score, even one from cleanup after every case has
// already been scored.
type Result struct {
	Cases        []CaseResult
	Satisfaction float64 // passed / total
	Threshold    float64 // the effective threshold Satisfaction was compared against
	Passed       bool    // Satisfaction >= Threshold
}

// AgentReport is safe to show the agent: its only field cannot carry
// a case's title, acceptance or command.
type AgentReport struct {
	FailingCaseIDs []string
}

// options holds New's configuration, built up by Option functions.
type options struct {
	root       string
	logger     *slog.Logger
	gateRunner *gate.Runner
}

// Option configures New.
type Option func(*options)

// WithRoot overrides the ONRISE_HOME directory New resolves, instead
// of $ONRISE_HOME (env var) or ~/.onrise.
func WithRoot(dir string) Option {
	return func(o *options) { o.root = dir }
}

// WithLogger sets the *slog.Logger Evaluate uses. Default: slog.Default().
func WithLogger(logger *slog.Logger) Option {
	return func(o *options) { o.logger = logger }
}

// WithGateRunner supplies the *gate.Runner Evaluate uses to run case
// commands, instead of the gate.New() New builds itself.
func WithGateRunner(r *gate.Runner) Option {
	return func(o *options) { o.gateRunner = r }
}

// Evaluator runs holdout suites against one source repository.
type Evaluator struct {
	sourceRepo          string
	root                string
	holdoutWorktreesDir string
	runsDir             string
	logger              *slog.Logger
	gateRunner          *gate.Runner
}

// New resolves ONRISE_HOME (WithRoot, else $ONRISE_HOME, else
// ~/.onrise), creates (or tightens) "<root>/holdout-worktrees" and
// "<root>/runs" at mode 0700, and returns an Evaluator bound to
// sourceRepo (not validated here: the first git command run against
// it fails clearly if it is not a repository).
func New(sourceRepo string, opts ...Option) (*Evaluator, error) {
	o := options{logger: slog.Default()}
	for _, opt := range opts {
		opt(&o)
	}
	if o.gateRunner == nil {
		o.gateRunner = gate.New()
	}

	root, err := resolveRoot(o.root)
	if err != nil {
		return nil, err
	}

	holdoutWorktreesDir := filepath.Join(root, "holdout-worktrees")
	if err := ensureDirNoSymlink(holdoutWorktreesDir, o.logger); err != nil {
		return nil, err
	}
	runsDir := filepath.Join(root, "runs")
	if err := ensureDirNoSymlink(runsDir, o.logger); err != nil {
		return nil, err
	}

	return &Evaluator{
		sourceRepo:          sourceRepo,
		root:                root,
		holdoutWorktreesDir: holdoutWorktreesDir,
		runsDir:             runsDir,
		logger:              o.logger,
		gateRunner:          o.gateRunner,
	}, nil
}

// validateComponent rejects s unless it is non-empty, not "." or
// "..", and contains no path separator or ASCII control character.
func validateComponent(s string) error {
	if s == "" || s == "." || s == ".." {
		return fmt.Errorf("scenario: invalid name %q: %w", s, ErrInvalidName)
	}
	for _, r := range s {
		if r == '/' || r == '\\' || r < 0x20 || r == 0x7f {
			return fmt.Errorf("scenario: invalid name %q: %w", s, ErrInvalidName)
		}
	}
	return nil
}

// resolveRoot returns the directory New should use: dir if non-empty
// (WithRoot), else $ONRISE_HOME if set and non-empty, else
// "<os.UserHomeDir()>/.onrise".
func resolveRoot(dir string) (string, error) {
	if dir != "" {
		return dir, nil
	}
	if env := os.Getenv("ONRISE_HOME"); env != "" {
		return env, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("scenario: resolve home directory: %w", err)
	}
	return filepath.Join(home, ".onrise"), nil
}

// ensureDirNoSymlink makes sure path exists, as a plain directory, at
// mode 0700, tightening and warning once if it is wider. A path that
// is a symlink is refused as ErrInvalidName, never followed.
func ensureDirNoSymlink(path string, logger *slog.Logger) error {
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			if err := os.MkdirAll(path, 0o700); err != nil {
				return fmt.Errorf("scenario: create %s: %w", path, err)
			}
			return nil
		}
		return fmt.Errorf("scenario: lstat %s: %w", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("scenario: %s is a symlink: %w", path, ErrInvalidName)
	}
	if !info.IsDir() {
		return fmt.Errorf("scenario: %s exists and is not a directory", path)
	}

	perm := info.Mode().Perm()
	if perm&^0o700 != 0 {
		logger.Warn("tightening holdout directory permissions", "path", path, "found_mode", perm.String())
		if err := os.Chmod(path, 0o700); err != nil { //nolint:gosec // 0700 is the directory's own target mode (owner-only), not world-writable
			return fmt.Errorf("scenario: chmod %s: %w", path, err)
		}
	}
	return nil
}
