package scenario

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/onrise-factory/runtime/internal/gate"
)

// ErrOutputExists is wrapped into the error Evaluate returns when a
// case's .stdout or .stderr file under
// ONRISE_HOME/runs/<run>/holdout/<attempt>/ already exists. It is
// never overwritten or appended to.
var ErrOutputExists = errors.New("scenario: holdout case output already exists")

// effectiveCaseTimeout turns Params.CaseTimeout into the timeout
// RunCommand uses: zero becomes DefaultCaseTimeout, a positive value
// is kept, a negative value is an error.
func effectiveCaseTimeout(d time.Duration) (time.Duration, error) {
	switch {
	case d < 0:
		return 0, fmt.Errorf("scenario: negative case timeout %s", d)
	case d == 0:
		return DefaultCaseTimeout, nil
	default:
		return d, nil
	}
}

// Evaluate reads the suite named by p, runs its cases in a
// worktree disposed of before Evaluate returns — on success, on any
// case failing, on an infrastructure error, and when ctx is
// cancelled alike — and scores the result.
//
// Returns exactly one of:
//   - (Result, AgentReport, nil) — every case ran to completion or a
//     clean timeout; AgentReport.FailingCaseIDs lists exactly the
//     cases whose ExitCode was non-zero or that timed out, in suite
//     order, possibly empty.
//   - (Result{}, AgentReport{}, err) — err wraps one of this
//     package's errors (ErrInvalidName, ErrSuiteNotFound,
//     ErrSuiteInvalid, ErrCaseNotFound, ErrCommitNotFound,
//     ErrInvalidThreshold, ErrWorktreeExists, ErrOutputExists), or
//     ctx's own error (errors.Is(err, context.Canceled) or
//     context.DeadlineExceeded holds when ctx was the cause), or an
//     unwrapped git/filesystem/process error for a failure this
//     package has no sentinel for. A failure during cleanup is joined
//     with errors.Join into whatever error the rest of the call
//     already had.
func (e *Evaluator) Evaluate(ctx context.Context, p Params) (result Result, report AgentReport, err error) {
	for _, name := range []string{p.Factory, p.Suite, p.Run, p.Attempt} {
		if err := validateComponent(name); err != nil {
			return Result{}, AgentReport{}, err
		}
	}
	caseTimeout, err := effectiveCaseTimeout(p.CaseTimeout)
	if err != nil {
		return Result{}, AgentReport{}, err
	}

	cases, minSatisfaction, err := readSuite(e.root, p.Factory, p.Suite, e.logger)
	if err != nil {
		return Result{}, AgentReport{}, err
	}
	if len(cases) == 0 {
		return Result{}, AgentReport{}, fmt.Errorf("scenario: suite %s has no usable cases: %w", p.Suite, ErrSuiteInvalid)
	}

	threshold, err := effectiveThreshold(p.Threshold, minSatisfaction)
	if err != nil {
		return Result{}, AgentReport{}, err
	}

	resolvedCommit, err := resolveCommit(ctx, e.sourceRepo, p.Commit)
	if err != nil {
		return Result{}, AgentReport{}, err
	}

	attemptDir, gitDir, err := createHoldoutWorktree(ctx, e.sourceRepo, e.holdoutWorktreesDir, p.Run, p.Attempt, resolvedCommit, e.logger)
	if err != nil {
		return Result{}, AgentReport{}, err
	}
	attemptInfo, err := os.Lstat(attemptDir)
	if err != nil {
		return Result{}, AgentReport{}, fmt.Errorf("scenario: lstat %s: %w", attemptDir, err)
	}
	defer func() {
		rmErr := removeOrReportVanished(e.sourceRepo, attemptDir, attemptInfo)
		if rmErr != nil {
			err = errors.Join(err, rmErr)
			result, report = Result{}, AgentReport{}
		}
	}()

	outputDir, err := ensureOutputDir(e.runsDir, p.Run, p.Attempt, e.logger)
	if err != nil {
		return Result{}, AgentReport{}, err
	}
	outputRoot, err := openOutputRoot(outputDir)
	if err != nil {
		return Result{}, AgentReport{}, err
	}
	defer func() { _ = outputRoot.Close() }()
	outputRootInfo, err := outputRoot.Stat(".")
	if err != nil {
		return Result{}, AgentReport{}, fmt.Errorf("scenario: stat output root: %w", err)
	}

	caseResults := make([]CaseResult, 0, len(cases))
	var failingIDs []string
	passed := 0
	for _, c := range cases {
		if err := resetWorktree(ctx, gitDir, attemptDir, resolvedCommit); err != nil {
			return Result{}, AgentReport{}, err
		}

		cmd := gate.Command{Argv: []string{c.command}, IsString: true}
		attempt, runErr := e.gateRunner.RunCommand(ctx, cmd, attemptDir, caseTimeout)
		if runErr != nil {
			return Result{}, AgentReport{}, runErr
		}
		if attempt.StartError != nil {
			return Result{}, AgentReport{}, fmt.Errorf("scenario: case %s failed to start: %w", c.id, attempt.StartError)
		}

		casePassed := attempt.ExitCode == 0
		if casePassed {
			passed++
		} else {
			failingIDs = append(failingIDs, c.id)
		}
		caseResults = append(caseResults, CaseResult{
			ID:       c.id,
			Passed:   casePassed,
			ExitCode: attempt.ExitCode,
			Duration: time.Duration(attempt.DurationMillis) * time.Millisecond,
		})

		// A case's command runs with the user's own rights and can
		// replace outputDir by name (for example, moving it into the
		// agent's own worktree); the already-open outputRoot would
		// then keep writing into wherever it was opened on, so check
		// identity before every write rather than only once.
		if same, _ := sameEntry(outputDir, outputRootInfo); !same {
			return Result{}, AgentReport{}, fmt.Errorf("scenario: output directory %s no longer names the directory holdout output was opened on", outputDir)
		}
		if err := writeCaseOutput(outputRoot, c.id, attempt.Stdout, attempt.Stderr); err != nil {
			return Result{}, AgentReport{}, err
		}
	}

	satisfaction := float64(passed) / float64(len(cases))
	result = Result{
		Cases:        caseResults,
		Satisfaction: satisfaction,
		Threshold:    threshold,
		Passed:       satisfaction >= threshold,
	}
	report = AgentReport{FailingCaseIDs: failingIDs}
	return result, report, nil
}

// ensureOutputDir builds runsDir/run/holdout/attempt level by level,
// refusing a symlink with ErrInvalidName at any level and otherwise
// creating or tightening each to 0700, each with its own warning if
// tightened (unlike a suite read's single aggregated warning).
func ensureOutputDir(runsDir, run, attempt string, logger *slog.Logger) (string, error) {
	dir := runsDir
	for _, segment := range []string{run, "holdout", attempt} {
		dir = filepath.Join(dir, segment)
		if err := ensureDirNoSymlink(dir, logger); err != nil {
			return "", err
		}
	}
	return dir, nil
}

// sameEntry reports whether path, Lstat'd now, is the same file or
// directory that info described earlier. A case's command runs with
// the user's own rights and can move, remove or replace anything it
// can reach, so this package never trusts a path name alone once it
// matters that the name still points at the specific entry it
// started with; it compares file identity (device and inode)
// instead.
func sameEntry(path string, info os.FileInfo) (bool, error) {
	now, err := os.Lstat(path)
	if err != nil {
		return false, err
	}
	return os.SameFile(info, now), nil
}

// openOutputRoot opens outputDir (refusing it if it is not, right
// now, a plain directory) as an os.Root, once, before the first
// case runs. Every later write goes through that already-open root,
// which keeps resolving to the directory it was opened on even if a
// case's own command later moves or replaces outputDir by name —
// callers must still check sameEntry against the root's own Stat(".")
// before relying on outputDir still naming that same directory.
func openOutputRoot(outputDir string) (*os.Root, error) {
	info, err := os.Lstat(outputDir)
	if err != nil {
		return nil, fmt.Errorf("scenario: lstat %s: %w", outputDir, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("scenario: %s is not a directory: %w", outputDir, ErrInvalidName)
	}
	root, err := os.OpenRoot(outputDir)
	if err != nil {
		return nil, fmt.Errorf("scenario: open output root %s: %w", outputDir, err)
	}
	return root, nil
}

// writeCaseOutput writes caseID's stdout and stderr through root,
// each as a new, 0600 file: a file already there is ErrOutputExists,
// never overwritten or appended to.
func writeCaseOutput(root *os.Root, caseID, stdout, stderr string) error {
	if err := writeOutputFile(root, caseID+".stdout", stdout); err != nil {
		return err
	}
	if err := writeOutputFile(root, caseID+".stderr", stderr); err != nil {
		return err
	}
	return nil
}

func writeOutputFile(root *os.Root, name, content string) error {
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("scenario: output file %s already exists: %w", name, ErrOutputExists)
		}
		return fmt.Errorf("scenario: create %s: %w", name, err)
	}
	if _, err := f.WriteString(content); err != nil {
		_ = f.Close()
		return fmt.Errorf("scenario: write %s: %w", name, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("scenario: close %s: %w", name, err)
	}
	return nil
}

// removeOrReportVanished removes attemptDir normally when it is
// still, by identity and not merely by name, the directory
// createdInfo described. If a case's own command moved it away, or
// moved it away and recreated an empty directory at the same path,
// attemptDir no longer identifies that directory: there is nothing
// of this call's own to remove by that name, so this reports
// ErrWorktreeVanished instead of a clean removal. Whatever now
// occupies attemptDir is still removed, since that path belongs to
// this call — os.RemoveAll is a no-op if nothing is there, and never
// follows a symlink out of attemptDir, only removes the link itself
// — and sourceRepo's stale worktree registration is pruned either way.
func removeOrReportVanished(sourceRepo, attemptDir string, createdInfo os.FileInfo) error {
	same, statErr := sameEntry(attemptDir, createdInfo)
	if same {
		return removeHoldoutWorktree(sourceRepo, attemptDir)
	}

	vanishedErr := fmt.Errorf("scenario: %s: %w", attemptDir, ErrWorktreeVanished)
	if statErr != nil && !errors.Is(statErr, fs.ErrNotExist) {
		vanishedErr = errors.Join(vanishedErr, fmt.Errorf("scenario: lstat %s: %w", attemptDir, statErr))
	}
	if rmErr := os.RemoveAll(attemptDir); rmErr != nil {
		vanishedErr = errors.Join(vanishedErr, fmt.Errorf("scenario: remove %s: %w", attemptDir, rmErr))
	}
	if pruneErr := pruneWorktrees(sourceRepo); pruneErr != nil {
		vanishedErr = errors.Join(vanishedErr, pruneErr)
	}
	return vanishedErr
}
