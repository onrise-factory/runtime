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
	if err := validateComponent(p.Factory); err != nil {
		return Result{}, AgentReport{}, err
	}
	if err := validateComponent(p.Suite); err != nil {
		return Result{}, AgentReport{}, err
	}
	if err := validateComponent(p.Run); err != nil {
		return Result{}, AgentReport{}, err
	}
	if err := validateComponent(p.Attempt); err != nil {
		return Result{}, AgentReport{}, err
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
	defer func() {
		if rmErr := removeHoldoutWorktree(e.sourceRepo, attemptDir); rmErr != nil {
			err = errors.Join(err, rmErr)
			result, report = Result{}, AgentReport{}
		}
	}()

	outputDir, err := ensureOutputDir(e.runsDir, p.Run, p.Attempt, e.logger)
	if err != nil {
		return Result{}, AgentReport{}, err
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

		if err := writeCaseOutput(outputDir, c.id, attempt.Stdout, attempt.Stderr); err != nil {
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

// ensureOutputDir builds runsDir/run/holdout/attempt, level by level,
// refusing a symlink with ErrInvalidName at any level (AC11) and
// otherwise creating or tightening each to 0700 (AC9's "one warning
// per directory" convention, since this is not a suite read).
func ensureOutputDir(runsDir, run, attempt string, logger *slog.Logger) (string, error) {
	runDir := filepath.Join(runsDir, run)
	if err := ensureDirNoSymlink(runDir, logger); err != nil {
		return "", err
	}
	holdoutDir := filepath.Join(runDir, "holdout")
	if err := ensureDirNoSymlink(holdoutDir, logger); err != nil {
		return "", err
	}
	attemptDir := filepath.Join(holdoutDir, attempt)
	if err := ensureDirNoSymlink(attemptDir, logger); err != nil {
		return "", err
	}
	return attemptDir, nil
}

// writeCaseOutput writes caseID's stdout and stderr under dir, each
// as a new, 0600 file: a file already there is ErrOutputExists,
// never overwritten or appended to.
func writeCaseOutput(dir, caseID, stdout, stderr string) error {
	if err := writeOutputFile(filepath.Join(dir, caseID+".stdout"), stdout); err != nil {
		return err
	}
	if err := writeOutputFile(filepath.Join(dir, caseID+".stderr"), stderr); err != nil {
		return err
	}
	return nil
}

func writeOutputFile(path, content string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // path is built from this package's own validated run/attempt/case names under ONRISE_HOME, not external input
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("scenario: output file %s already exists: %w", path, ErrOutputExists)
		}
		return fmt.Errorf("scenario: create %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()
	if _, err := f.WriteString(content); err != nil {
		return fmt.Errorf("scenario: write %s: %w", path, err)
	}
	return nil
}
