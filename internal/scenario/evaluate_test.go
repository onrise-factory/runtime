package scenario

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/gate"
)

type evalCase struct {
	name, title, acceptance, command string
}

// newEvaluateFixture builds a source git repo with one commit and an
// ONRISE_HOME holding a suite listing testCases in order, and returns
// an Evaluator (with a short gate stop grace, so timeout/cancel tests
// run quickly) bound to it.
func newEvaluateFixture(t *testing.T, minSatisfaction float64, testCases []evalCase) (eval *Evaluator, home, factory, suite, repoDir, baseCommit string) {
	t.Helper()
	repoDir, baseCommit = initTestRepo(t)
	home = t.TempDir()
	factory, suite = "acme", "demo"

	var caseList strings.Builder
	files := map[string]string{}
	for _, c := range testCases {
		caseList.WriteString("  - " + c.name + "\n")
		title := c.title
		if title == "" {
			title = c.name
		}
		acceptance := c.acceptance
		if acceptance == "" {
			acceptance = "ok"
		}
		files[c.name+".yaml"] = fmt.Sprintf("title: %q\nacceptance: %q\ncommand: %q\n", title, acceptance, c.command)
	}
	suiteYAML := fmt.Sprintf("name: demo\nminSatisfaction: %v\ncases:\n%s", minSatisfaction, caseList.String())
	writeSuiteFiles(t, home, factory, suite, suiteYAML, files)

	eval, err := New(repoDir, WithRoot(home), WithGateRunner(gate.New(gate.WithStopGrace(200*time.Millisecond))))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return eval, home, factory, suite, repoDir, baseCommit
}

func baseParams(factory, suite, run, attempt, commit string) Params {
	return Params{Factory: factory, Suite: suite, Run: run, Attempt: attempt, Commit: commit}
}

func isZeroResult(r Result) bool {
	return len(r.Cases) == 0 && r.Satisfaction == 0 && r.Threshold == 0 && !r.Passed
}

func isZeroReport(r AgentReport) bool {
	return len(r.FailingCaseIDs) == 0
}

func assertWorktreeGone(t *testing.T, repoDir, home, run, attempt string) {
	t.Helper()
	attemptDir := filepath.Join(home, "holdout-worktrees", run, attempt)
	if _, err := os.Stat(attemptDir); !os.IsNotExist(err) {
		t.Errorf("attempt dir still exists (err=%v)", err)
	}
	out := fixtureGit(t, repoDir, "worktree", "list", "--porcelain")
	if strings.Contains(out, attemptDir) {
		t.Errorf("worktree listing still mentions %s:\n%s", attemptDir, out)
	}
}

func TestEvaluate_AllCasesPass(t *testing.T) {
	eval, _, factory, suite, _, baseCommit := newEvaluateFixture(t, 1.0, []evalCase{
		{name: "case1", command: "true"},
		{name: "case2", command: "true"},
		{name: "case3", command: "true"},
	})

	result, report, err := eval.Evaluate(context.Background(), baseParams(factory, suite, "run1", "attempt1", baseCommit))
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	if result.Satisfaction != 1.0 {
		t.Errorf("Satisfaction = %v, want 1.0", result.Satisfaction)
	}
	if len(result.Cases) != 3 {
		t.Fatalf("len(Cases) = %d, want 3", len(result.Cases))
	}
	for _, c := range result.Cases {
		if !c.Passed || c.ExitCode != 0 {
			t.Errorf("case %s: Passed=%v ExitCode=%d, want true/0", c.ID, c.Passed, c.ExitCode)
		}
	}
	if len(report.FailingCaseIDs) != 0 {
		t.Errorf("FailingCaseIDs = %v, want empty", report.FailingCaseIDs)
	}
}

func TestEvaluate_MixedResultSatisfiesBoundary(t *testing.T) {
	eval, _, factory, suite, _, baseCommit := newEvaluateFixture(t, 1.0, []evalCase{
		{name: "case1", command: "true"},
		{name: "case2", command: "true"},
		{name: "case3", command: "false"},
	})

	t66 := 0.66
	result, _, err := eval.Evaluate(context.Background(), withThreshold(baseParams(factory, suite, "run1", "attempt1", baseCommit), &t66))
	if err != nil {
		t.Fatalf("Evaluate (0.66): %v", err)
	}
	if !result.Passed {
		t.Errorf("Passed = false at threshold 0.66 with satisfaction %v, want true", result.Satisfaction)
	}

	t67 := 0.67
	result, _, err = eval.Evaluate(context.Background(), withThreshold(baseParams(factory, suite, "run1", "attempt2", baseCommit), &t67))
	if err != nil {
		t.Fatalf("Evaluate (0.67): %v", err)
	}
	if result.Passed {
		t.Errorf("Passed = true at threshold 0.67 with satisfaction %v, want false", result.Satisfaction)
	}

	evalAll, _, factoryAll, suiteAll, _, baseCommitAll := newEvaluateFixture(t, 1.0, []evalCase{
		{name: "case1", command: "true"},
		{name: "case2", command: "true"},
		{name: "case3", command: "true"},
	})
	result, _, err = evalAll.Evaluate(context.Background(), baseParams(factoryAll, suiteAll, "run1", "attempt1", baseCommitAll))
	if err != nil {
		t.Fatalf("Evaluate (3/3): %v", err)
	}
	if !result.Passed {
		t.Errorf("Passed = false for 3/3 against 1.0, want true")
	}
}

func withThreshold(p Params, threshold *float64) Params {
	p.Threshold = threshold
	return p
}

func TestEvaluate_CaseTimeoutCountsAsFailedNotError(t *testing.T) {
	eval, _, factory, suite, _, baseCommit := newEvaluateFixture(t, 1.0, []evalCase{
		{name: "case1", command: "sleep 30"},
	})

	p := baseParams(factory, suite, "run1", "attempt1", baseCommit)
	p.CaseTimeout = 300 * time.Millisecond
	result, _, err := eval.Evaluate(context.Background(), p)
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	if len(result.Cases) != 1 || result.Cases[0].Passed {
		t.Errorf("Cases = %+v, want one failed case", result.Cases)
	}
}

func TestCaseTimeout(t *testing.T) {
	tests := []struct {
		name    string
		in      time.Duration
		want    time.Duration
		wantErr bool
	}{
		{name: "zero gives default", in: 0, want: DefaultCaseTimeout},
		{name: "positive is kept", in: 5 * time.Second, want: 5 * time.Second},
		{name: "negative is an error", in: -1, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := effectiveCaseTimeout(tt.in)
			if tt.wantErr {
				if err == nil {
					t.Error("err = nil, want error")
				}
				return
			}
			if err != nil {
				t.Fatalf("effectiveCaseTimeout: %v", err)
			}
			if got != tt.want {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestEvaluate_CleanupFailureReturnsNoResult(t *testing.T) {
	repoDir, baseCommit := initTestRepo(t)
	home := t.TempDir()
	factory, suite := "acme", "demo"
	movedRepoDir := repoDir + "-moved"
	writeSuiteFiles(t, home, factory, suite, "name: demo\nminSatisfaction: 1\ncases:\n  - case1\n", map[string]string{
		"case1.yaml": fmt.Sprintf("title: t\nacceptance: a\ncommand: %q\n", fmt.Sprintf("mv %s %s", repoDir, movedRepoDir)),
	})
	eval, err := New(repoDir, WithRoot(home), WithGateRunner(gate.New(gate.WithStopGrace(200*time.Millisecond))))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	result, report, err := eval.Evaluate(context.Background(), baseParams(factory, suite, "run1", "attempt1", baseCommit))
	if err == nil {
		t.Fatal("Evaluate error = nil, want non-nil (source repo was moved away during the case)")
	}
	if !isZeroResult(result) {
		t.Errorf("Result = %+v, want zero", result)
	}
	if !isZeroReport(report) {
		t.Errorf("AgentReport = %+v, want zero", report)
	}
	// Restore so t.TempDir() cleanup of movedRepoDir's original parent doesn't choke.
	_ = os.Rename(movedRepoDir, repoDir)
}

func TestEvaluate_AgentReportCarriesOnlyFailingIDs(t *testing.T) {
	eval, _, factory, suite, _, baseCommit := newEvaluateFixture(t, 1.0, []evalCase{
		{name: "case1", command: "true"},
		{name: "case2", title: "MARKERTITLE_XYZ", acceptance: "MARKERACC_XYZ", command: "echo MARKERCMD_XYZ; exit 1"},
	})

	result, report, err := eval.Evaluate(context.Background(), baseParams(factory, suite, "run1", "attempt1", baseCommit))
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	if len(report.FailingCaseIDs) != 1 || report.FailingCaseIDs[0] != "case2" {
		t.Errorf("FailingCaseIDs = %v, want [case2]", report.FailingCaseIDs)
	}
	dump := fmt.Sprintf("%+v", report)
	for _, marker := range []string{"MARKERTITLE_XYZ", "MARKERACC_XYZ", "MARKERCMD_XYZ"} {
		if strings.Contains(dump, marker) {
			t.Errorf("AgentReport dump contains marker %q: %s", marker, dump)
		}
	}
	_ = result
}

// seedUntouchedFile writes content at path (creating its parent
// directory) and returns a closure asserting path's content is still
// exactly what was written — used to prove Evaluate never touches
// files outside the run/attempt output tree it owns.
func seedUntouchedFile(t *testing.T, path, content string) func() {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	return func() {
		t.Helper()
		got, err := os.ReadFile(path) //nolint:gosec // fixture path
		if err != nil {
			t.Fatalf("ReadFile %s: %v", path, err)
		}
		if string(got) != content {
			t.Errorf("%s changed: got %q, want %q", path, got, content)
		}
	}
}

func TestEvaluate_StoresOutputFilesWithCorrectModesAndContent(t *testing.T) {
	eval, home, factory, suite, _, baseCommit := newEvaluateFixture(t, 0, []evalCase{
		{name: "case1", command: "echo stdout-case1; echo stderr-case1 1>&2"},
		{name: "case2", command: "echo stdout-case2; echo stderr-case2 1>&2; exit 1"},
	})

	// Pre-made agent worktree and transcript, to prove Evaluate never touches either.
	assertAgentUnchanged := seedUntouchedFile(t, filepath.Join(home, "worktrees", "run1", "agent-owned.txt"), "agent content\n")
	assertTranscriptUnchanged := seedUntouchedFile(t, filepath.Join(home, "runs", "run1", "transcript.jsonl"), `{"line":1}`+"\n")

	result, _, err := eval.Evaluate(context.Background(), baseParams(factory, suite, "run1", "attempt1", baseCommit))
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	if len(result.Cases) != 2 {
		t.Fatalf("len(Cases) = %d, want 2", len(result.Cases))
	}

	outputDir := filepath.Join(home, "runs", "run1", "holdout", "attempt1")
	for _, dir := range []string{filepath.Join(home, "runs", "run1"), filepath.Join(home, "runs", "run1", "holdout"), outputDir} {
		info, err := os.Stat(dir)
		if err != nil {
			t.Fatalf("stat %s: %v", dir, err)
		}
		if got := info.Mode().Perm(); got != 0o700 {
			t.Errorf("%s mode = %o, want 0700", dir, got)
		}
	}

	checks := []struct {
		file, want string
	}{
		{"case1.stdout", "stdout-case1\n"},
		{"case1.stderr", "stderr-case1\n"},
		{"case2.stdout", "stdout-case2\n"},
		{"case2.stderr", "stderr-case2\n"},
	}
	for _, c := range checks {
		path := filepath.Join(outputDir, c.file)
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat %s: %v", path, err)
		}
		if got := info.Mode().Perm(); got != 0o600 {
			t.Errorf("%s mode = %o, want 0600", path, got)
		}
		data, err := os.ReadFile(path) //nolint:gosec // path built from t.TempDir() fixture
		if err != nil {
			t.Fatalf("ReadFile %s: %v", path, err)
		}
		if string(data) != c.want {
			t.Errorf("%s content = %q, want %q", path, data, c.want)
		}
	}

	assertAgentUnchanged()
	assertTranscriptUnchanged()
}

func TestEvaluate_PreexistingOutputFileReturnsErrOutputExists(t *testing.T) {
	eval, home, factory, suite, _, baseCommit := newEvaluateFixture(t, 1.0, []evalCase{
		{name: "case1", command: "true"},
	})

	outputDir := filepath.Join(home, "runs", "run1", "holdout", "attempt1")
	if err := os.MkdirAll(outputDir, 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(outputDir, "case1.stdout"), []byte("stale\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	result, _, err := eval.Evaluate(context.Background(), baseParams(factory, suite, "run1", "attempt1", baseCommit))
	if !errors.Is(err, ErrOutputExists) {
		t.Errorf("Evaluate error = %v, want ErrOutputExists", err)
	}
	if !isZeroResult(result) {
		t.Errorf("Result = %+v, want zero", result)
	}
}

func TestEvaluate_CancelledContextReturnsCtxErrAndRemovesWorktree(t *testing.T) {
	eval, home, factory, suite, repoDir, baseCommit := newEvaluateFixture(t, 1.0, []evalCase{
		{name: "case1", command: "sleep 30"},
	})

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)

	result, report, err := eval.Evaluate(ctx, baseParams(factory, suite, "run1", "attempt1", baseCommit))
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Evaluate error = %v, want context.Canceled", err)
	}
	if !isZeroResult(result) {
		t.Errorf("Result = %+v, want zero", result)
	}
	if !isZeroReport(report) {
		t.Errorf("AgentReport = %+v, want zero", report)
	}
	assertWorktreeGone(t, repoDir, home, "run1", "attempt1")
}

func TestEvaluate_FailingCaseRemovesWorktree(t *testing.T) {
	eval, home, factory, suite, repoDir, baseCommit := newEvaluateFixture(t, 1.0, []evalCase{
		{name: "case1", command: "exit 3"},
	})

	result, _, err := eval.Evaluate(context.Background(), baseParams(factory, suite, "run1", "attempt1", baseCommit))
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	if result.Cases[0].ExitCode != 3 || result.Cases[0].Passed {
		t.Errorf("Cases[0] = %+v, want ExitCode 3, Passed false", result.Cases[0])
	}
	assertWorktreeGone(t, repoDir, home, "run1", "attempt1")
}

func TestEvaluate_TwoAttemptsKeepSeparateOutput(t *testing.T) {
	eval, home, factory, suite, _, baseCommit := newEvaluateFixture(t, 1.0, []evalCase{
		{name: "case1", command: "echo first"},
	})

	if _, _, err := eval.Evaluate(context.Background(), baseParams(factory, suite, "run1", "1", baseCommit)); err != nil {
		t.Fatalf("Evaluate attempt 1: %v", err)
	}
	firstOutput := filepath.Join(home, "runs", "run1", "holdout", "1", "case1.stdout")
	before, err := os.ReadFile(firstOutput) //nolint:gosec // fixture path
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}

	if _, _, err := eval.Evaluate(context.Background(), baseParams(factory, suite, "run1", "2", baseCommit)); err != nil {
		t.Fatalf("Evaluate attempt 2: %v", err)
	}

	after, err := os.ReadFile(firstOutput) //nolint:gosec // fixture path
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(before) != string(after) {
		t.Error("first attempt's output changed after second attempt ran")
	}
	if _, err := os.Stat(filepath.Join(home, "runs", "run1", "holdout", "2", "case1.stdout")); err != nil {
		t.Errorf("second attempt's output missing: %v", err)
	}
}

func TestEvaluate_SymlinkedRunOrOutputDirectoryReturnsErrInvalidName(t *testing.T) {
	tests := []struct {
		name string
		link func(home string) string // returns the symlinked path
	}{
		{name: "holdout-worktrees/<run>", link: func(home string) string { return filepath.Join(home, "holdout-worktrees", "run1") }},
		{name: "runs/<run>", link: func(home string) string { return filepath.Join(home, "runs", "run1") }},
		{name: "runs/<run>/holdout", link: func(home string) string { return filepath.Join(home, "runs", "run1", "holdout") }},
		{name: "runs/<run>/holdout/<attempt>", link: func(home string) string { return filepath.Join(home, "runs", "run1", "holdout", "attempt1") }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			eval, home, factory, suite, _, baseCommit := newEvaluateFixture(t, 1.0, []evalCase{
				{name: "case1", command: "true"},
			})

			target := t.TempDir()
			linkPath := tt.link(home)
			if err := os.MkdirAll(filepath.Dir(linkPath), 0o700); err != nil {
				t.Fatalf("MkdirAll: %v", err)
			}
			if err := os.Symlink(target, linkPath); err != nil {
				t.Fatalf("Symlink: %v", err)
			}

			if _, _, err := eval.Evaluate(context.Background(), baseParams(factory, suite, "run1", "attempt1", baseCommit)); !errors.Is(err, ErrInvalidName) {
				t.Errorf("Evaluate error = %v, want ErrInvalidName", err)
			}
			entries, err := os.ReadDir(target)
			if err != nil {
				t.Fatalf("ReadDir target: %v", err)
			}
			if len(entries) != 0 {
				t.Errorf("symlink target is not empty: %v", entries)
			}
		})
	}
}

func TestEvaluate_OutputDirReplacedBySymlinkNeverWritesThroughIt(t *testing.T) {
	repoDir, baseCommit := initTestRepo(t)
	home := t.TempDir()
	factory, suite := "acme", "demo"
	attackerDir := t.TempDir()

	outputDir := filepath.Join(home, "runs", "run1", "holdout", "attempt1")
	caseCmd := fmt.Sprintf("rm -rf %s; ln -s %s %s", outputDir, attackerDir, outputDir)
	writeSuiteFiles(t, home, factory, suite, "name: demo\nminSatisfaction: 1\ncases:\n  - case1\n", map[string]string{
		"case1.yaml": fmt.Sprintf("title: t\nacceptance: a\ncommand: %q\n", caseCmd),
	})
	eval, err := New(repoDir, WithRoot(home), WithGateRunner(gate.New(gate.WithStopGrace(200*time.Millisecond))))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	_, _, _ = eval.Evaluate(context.Background(), baseParams(factory, suite, "run1", "attempt1", baseCommit))

	entries, rerr := os.ReadDir(attackerDir)
	if rerr != nil {
		t.Fatalf("ReadDir attacker dir: %v", rerr)
	}
	if len(entries) != 0 {
		t.Errorf("attacker directory is not empty: %v (case output was redirected there via the replaced output directory)", entries)
	}
}

func TestEvaluate_WorktreeMovedAwayDuringCaseReturnsErrorNoScore(t *testing.T) {
	tests := []struct {
		name    string
		command string
	}{
		{name: "moved away", command: `mv "$(pwd)" "$(pwd).moved"`},
		// The attempt path is recreated empty afterward: removeOrReportVanished
		// must not mistake that empty replacement for the directory it
		// created and report a clean removal.
		{name: "moved and replaced", command: `old="$(pwd)"; mv "$old" "$old.moved" && mkdir "$old"`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			eval, home, factory, suite, repoDir, baseCommit := newEvaluateFixture(t, 1.0, []evalCase{
				{name: "case1", command: tt.command},
			})

			result, report, err := eval.Evaluate(context.Background(), baseParams(factory, suite, "run1", "attempt1", baseCommit))
			if !errors.Is(err, ErrWorktreeVanished) {
				t.Errorf("Evaluate error = %v, want ErrWorktreeVanished", err)
			}
			if !isZeroResult(result) {
				t.Errorf("Result = %+v, want zero", result)
			}
			if !isZeroReport(report) {
				t.Errorf("AgentReport = %+v, want zero", report)
			}

			attemptDir := filepath.Join(home, "holdout-worktrees", "run1", "attempt1")
			if _, err := os.Stat(attemptDir + ".moved"); err != nil {
				t.Errorf("moved worktree files are gone, want them left where the case put them: %v", err)
			}
			listing := fixtureGit(t, repoDir, "worktree", "list", "--porcelain")
			if strings.Contains(listing, attemptDir) {
				t.Errorf("worktree listing still mentions %s:\n%s", attemptDir, listing)
			}
		})
	}
}

func TestEvaluate_OutputDirMovedDuringCaseReturnsErrorNoScore(t *testing.T) {
	repoDir, baseCommit := initTestRepo(t)
	home := t.TempDir()
	factory, suite := "acme", "demo"

	outputDir := filepath.Join(home, "runs", "run1", "holdout", "attempt1")
	agentWorktreesDir := filepath.Join(home, "worktrees", "run1")
	caseCmd := fmt.Sprintf("mkdir -p %s && mv %s %s/", agentWorktreesDir, outputDir, agentWorktreesDir)
	writeSuiteFiles(t, home, factory, suite, "name: demo\nminSatisfaction: 1\ncases:\n  - case1\n", map[string]string{
		"case1.yaml": fmt.Sprintf("title: t\nacceptance: a\ncommand: %q\n", caseCmd),
	})
	eval, err := New(repoDir, WithRoot(home), WithGateRunner(gate.New(gate.WithStopGrace(200*time.Millisecond))))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	result, _, err := eval.Evaluate(context.Background(), baseParams(factory, suite, "run1", "attempt1", baseCommit))
	if err == nil {
		t.Fatal("Evaluate error = nil, want non-nil (output directory was moved into the agent's own worktree during the case)")
	}
	if !isZeroResult(result) {
		t.Errorf("Result = %+v, want zero", result)
	}

	leaked := filepath.Join(agentWorktreesDir, "attempt1", "case1.stdout")
	if _, statErr := os.Stat(leaked); statErr == nil {
		t.Errorf("case output was written into the moved directory at %s", leaked)
	}
}

func TestEvaluate_ResetsWorktreeBetweenCases(t *testing.T) {
	eval, _, factory, suite, _, baseCommit := newEvaluateFixture(t, 1.0, []evalCase{
		{name: "case1", command: "echo dirtied > README.md; echo stray > untracked.txt"},
		{name: "case2", command: `test "$(cat README.md)" = "test repo" && [ ! -e untracked.txt ]`},
	})

	result, _, err := eval.Evaluate(context.Background(), baseParams(factory, suite, "run1", "attempt1", baseCommit))
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	if len(result.Cases) != 2 || !result.Cases[1].Passed {
		t.Errorf("Cases = %+v, want case2 to pass against a worktree reset clean before it ran", result.Cases)
	}
}
