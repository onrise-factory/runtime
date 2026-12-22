package engine_test

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/engine"
	"github.com/onrise-factory/runtime/internal/testkit/fakeagent"
	"github.com/onrise-factory/runtime/internal/testkit/fakegithub"
	"github.com/onrise-factory/runtime/spike/harness"
)

// TestMain re-execs this test binary as the runtime-under-test child
// process spike/harness's orchestrator (spike/harness/run.go's
// startChild) spawns for every Start/Resume/Approve/Cancel call, and as
// the fake agent/GitHub binaries it also spawns — all three roles played
// by the one already-built test binary (harness.RunParams.Binary =
// os.Args[0], set in TestHarnessMatrix), exactly as spike/cmd/recovery's
// own main() dispatches on argv0 and the -runtime-under-test flag.
// Checking for "-runtime-under-test" is a literal scan of os.Args, done
// before flag.Parse is ever called (design.md's "Orchestrator revision",
// item 1): this is the one honest signal distinguishing a genuine
// recovery-harness child invocation from an ordinary `go test` run,
// which must never be misrouted into runHarnessChild.
func TestMain(m *testing.M) {
	switch filepath.Base(os.Args[0]) {
	case "fakeagent":
		os.Exit(fakeagent.Run(os.Args[1:], os.Stdout))
		return
	case "fakegithub":
		os.Exit(fakegithub.Run(os.Args[1:], os.Stdout, os.Stderr))
		return
	}
	for _, a := range os.Args[1:] {
		if a == "-runtime-under-test" {
			os.Exit(runHarnessChild(os.Args[1:]))
			return
		}
	}
	os.Exit(m.Run())
}

// checkAnnouncingFDs confirms, via fstat rather than merely trusting
// harness.AnnouncingFDsEnv's presence, that fd 3 and fd 4 are actually
// open pipes before runHarnessChild wraps either one in an *os.File —
// the same defensive check spike/cmd/recovery's own runChild makes,
// guarding against a process that reached this function any other way
// handing the Go runtime's own epoll fd to an *os.File whose finalizer
// would close it and crash the netpoller.
func checkAnnouncingFDs() error {
	for _, fd := range [2]int{3, 4} {
		var st syscall.Stat_t
		if err := syscall.Fstat(fd, &st); err != nil {
			return fmt.Errorf("fd %d is not open (child mode must be started by the harness): %w", fd, err)
		}
		if st.Mode&syscall.S_IFMT != syscall.S_IFIFO {
			return fmt.Errorf("fd %d is not a pipe (child mode must be started by the harness)", fd)
		}
	}
	return nil
}

// runHarnessChild dispatches one Start/Resume/Approve/Cancel call for
// the registered harnessEngineName engine, over the fd-3/fd-4
// rendezvous protocol harness.StartAnnouncingProcess wires into this
// process's inherited file descriptors. It is never a supported public
// interface — only spike/harness's own orchestrator, via
// StartAnnouncingProcess, ever starts a process that reaches it.
func runHarnessChild(args []string) (exitCode int) {
	fs := flag.NewFlagSet("engine-harness-child", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	runtimeUnderTest := fs.Bool("runtime-under-test", false, "")
	engineName := fs.String("engine", "", "")
	home := fs.String("home", "", "")
	worktree := fs.String("worktree", "", "")
	githubAddr := fs.String("github-addr", "", "")
	agentBinary := fs.String("agent-binary", "", "")
	action := fs.String("action", "", "")
	runID := fs.String("run-id", "", "")
	step := fs.String("step", "", "")
	attemptID := fs.String("attempt-id", "", "")
	gate := fs.String("gate", "", "")
	approver := fs.String("approver", "", "")
	approved := fs.Bool("approved", false, "")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *step == "K2" && *action == "resume" {
		defer func() {
			_ = os.WriteFile(filepath.Join(*home, "k2-resume-outcome.txt"), []byte(strconv.Itoa(exitCode)), 0o600)
		}()
	}
	if !*runtimeUnderTest {
		fmt.Fprintln(os.Stderr, "engine-harness: child mode requires -runtime-under-test") //nolint:errcheck // best-effort diagnostic
		return 2
	}
	if os.Getenv(harness.AnnouncingFDsEnv) != "1" {
		fmt.Fprintln(os.Stderr, "engine-harness: child mode must be started by the harness, not invoked directly") //nolint:errcheck // best-effort diagnostic
		return 2
	}
	e, ok := harness.Lookup(*engineName)
	if !ok {
		fmt.Fprintf(os.Stderr, "engine-harness: unknown engine %q\n", *engineName) //nolint:errcheck // best-effort diagnostic
		return 2
	}
	if err := checkAnnouncingFDs(); err != nil {
		fmt.Fprintf(os.Stderr, "engine-harness: %v\n", err) //nolint:errcheck // best-effort diagnostic
		return 2
	}

	fd3 := os.NewFile(3, "fd3")
	fd4 := os.NewFile(4, "fd4")
	defer func() { _ = fd3.Close() }()
	defer func() { _ = fd4.Close() }()
	ann := harness.NewAnnouncerWithAck(fd3, fd4)
	env := &harness.Env{
		Home:        *home,
		WorktreeDir: *worktree,
		GitHubAddr:  *githubAddr,
		AgentBinary: *agentBinary,
		Announce:    ann.Announce,
		Status:      ann.Status,
	}
	spec := harness.RunSpec{RunID: *runID, Step: *step, AttemptID: *attemptID}

	var err error
	if *step == "K2" && (*action == "start" || *action == "resume") {
		role := "original"
		if *action == "resume" {
			role = "replay"
		}
		if setErr := os.Setenv("ONRISE_K2_AGENT_EDIT_ROLE", role); setErr != nil {
			return 2
		}
	}
	switch *action {
	case "start":
		err = e.Start(context.Background(), env, spec)
	case "resume":
		err = e.Resume(context.Background(), env, spec)
	case "approve":
		decision := harness.ApprovalDecision{Gate: *gate, Attempt: spec.AttemptID, Approver: *approver, Approved: *approved}
		err = e.Approve(context.Background(), env, decision)
	case "cancel":
		err = e.Cancel(context.Background(), env, spec)
	default:
		fmt.Fprintf(os.Stderr, "engine-harness: unknown action %q\n", *action) //nolint:errcheck // best-effort diagnostic
		return 2
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "engine-harness: action %q on engine %q failed: %s\n", *action, *engineName, harnessChildFailureCause(err)) //nolint:errcheck // best-effort diagnostic
		return 1
	}
	return 0
}

// harnessChildFailureCause reduces err to a diagnostic safe for
// runHarnessChild to write to this child's captured stderr --
// spike/harness/run.go's classifyChildStderr later reads that stderr
// from a less-trusted position (this process has already exited,
// possibly having run arbitrary agent code) and must never be handed
// err's own %v text verbatim. The one case this recognizes, via
// errors.Is rather than any text match, is this module's own
// Engine.Send (called only from shimEngine.Approve above) returning its
// documented, exported sentinel engine.ErrNoMatchingWait: a late or
// mismatched approval decision for a run no longer waiting at that
// gate/attempt. That failure is a genuine, expected outcome of the real
// engine-adapter's own approve path (not a bug), so it deserves a
// fixed, literal label of its own, "no-matching-wait", instead of
// collapsing into the same generic shape as every other action
// failure. Anything else falls back to err's own %v text, exactly as
// before this diagnostic existed.
func harnessChildFailureCause(err error) string {
	if errors.Is(err, engine.ErrNoMatchingWait) {
		return "no-matching-wait"
	}
	return fmt.Sprintf("%v", err)
}

// TestHarnessChildFailureCause_RealSend_ClassifiesAsNoMatchingWait is
// the producer-level regression for harnessChildFailureCause: it drives
// this module's own *engine.Engine through a real Start then a Send
// with the wrong gate (the same mismatch
// TestSend_MismatchedRunOrGate_DoesNotResume in engine_test.go proves
// resumes nothing), so the error handed to harnessChildFailureCause is
// the real engine.ErrNoMatchingWait value Engine.Send actually returns,
// never a hand-constructed stand-in -- proving the errors.Is branch
// above actually matches what the real engine-adapter's approve path
// can genuinely produce.
func TestHarnessChildFailureCause_RealSend_ClassifiesAsNoMatchingWait(t *testing.T) {
	eng, store := newTestEngine(t, &fakeExecutor{result: core.StepResult{Status: core.StepSucceeded}})
	run := createRun(t, store, "run-no-matching-wait")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}

	startDone := make(chan error, 1)
	go func() { startDone <- eng.Start(context.Background(), run.ID, attempt, "g1") }()
	if err := <-startDone; err != nil {
		t.Fatalf("Start: %v", err)
	}

	err := eng.Send(context.Background(), run.ID, "wrong-gate", string(attempt.ID), "alice", true)
	if !errors.Is(err, engine.ErrNoMatchingWait) {
		t.Fatalf("Send with wrong gate: err = %v, want ErrNoMatchingWait", err)
	}

	got := harnessChildFailureCause(err)
	if got != "no-matching-wait" {
		t.Errorf("harnessChildFailureCause(%v) = %q, want %q", err, got, "no-matching-wait")
	}
}

// prepareHarnessFakes places two copies of this already-running test
// binary into destDir, named fakeagent and fakegithub, so
// harness.RunParams.AgentBinary/GitHubBinary can point at them: argv0
// dispatch in TestMain routes a process started under either name to
// fakeagent.Run / fakegithub.Run.
func prepareHarnessFakes(destDir string) (agentBin, githubBin string, err error) {
	self, err := os.Executable()
	if err != nil {
		return "", "", fmt.Errorf("locate running test binary: %w", err)
	}
	agentBin, err = copyHarnessBinary(self, filepath.Join(destDir, "fakeagent"))
	if err != nil {
		return "", "", err
	}
	githubBin, err = copyHarnessBinary(self, filepath.Join(destDir, "fakegithub"))
	if err != nil {
		return "", "", err
	}
	return agentBin, githubBin, nil
}

// copyHarnessBinary places a copy of (or, failing that, a hard link to)
// src at dst, executable, and returns dst — a hard link first since it
// is instant and avoids doubling disk usage for a multi-megabyte test
// binary, falling back to a real copy when destDir is on a different
// filesystem than src.
func copyHarnessBinary(src, dst string) (string, error) {
	if err := os.Link(src, dst); err == nil {
		return dst, nil
	}
	in, err := os.Open(src) //nolint:gosec // src is this process's own executable path from os.Executable, not external input
	if err != nil {
		return "", err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o700) //nolint:gosec // dst is a fresh file under this test's own temp build dir; executable bits are required to run it
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(out, in); err != nil { //nolint:gosec // bounded by src's own size: this process's executable, not attacker-controlled input
		_ = out.Close()
		return "", err
	}
	return dst, out.Close()
}

// harnessKillPointOrder mirrors spike/harness/report.go's own
// killPointOrder: the fixed K1..K7 sequence, so a missing kill point in
// results.KillPoints is reported explicitly rather than silently
// skipped.
var harnessKillPointOrder = []string{"K1", "K2", "K3", "K4", "K5", "K6", "K7"}

// TestHarnessMatrix proves AC5 and AC6: it drives shimEngine (this
// package's own *engine.Engine, via the shim above) through every kill
// point K1-K7, ONRISE_HARNESS_ITERATIONS times each (default 10),
// asserting zero invariant failures, and writes the JSON+Markdown
// results spike/harness/report.go produces to ONRISE_HARNESS_RESULTS
// (default a fresh t.TempDir()) — the same files
// .github/workflows/engine-harness-50.yml uploads as a CI artifact when
// run with ONRISE_HARNESS_ITERATIONS=50.
func TestHarnessMatrix(t *testing.T) {
	t.Setenv("ONRISE_K2_FAILURE_EVIDENCE", "1")
	iterations := 10
	if v := os.Getenv("ONRISE_HARNESS_ITERATIONS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			t.Fatalf("ONRISE_HARNESS_ITERATIONS=%q must be a positive integer", v)
		}
		iterations = n
	}

	buildDir := t.TempDir()
	agentBin, githubBin, err := prepareHarnessFakes(buildDir)
	if err != nil {
		t.Fatalf("prepareHarnessFakes: %v", err)
	}

	p := harness.RunParams{
		Engine:        harnessEngineName,
		Iterations:    iterations,
		Seed:          1,
		Binary:        os.Args[0],
		AgentBinary:   agentBin,
		GitHubBinary:  githubBin,
		EngineVersion: harnessEngineName,
	}
	results, err := harness.Run(context.Background(), p)
	if err != nil {
		t.Fatalf("harness.Run: %v", err)
	}

	outDir := os.Getenv("ONRISE_HARNESS_RESULTS")
	if outDir == "" {
		outDir = t.TempDir()
	}
	if err := os.MkdirAll(outDir, 0o750); err != nil { //nolint:gosec // outDir comes from ONRISE_HARNESS_RESULTS, set by the developer or CI workflow running this test, never external input
		t.Fatalf("creating %s: %v", outDir, err)
	}
	jsonPath := filepath.Join(outDir, harnessEngineName+".json")
	mdPath := filepath.Join(outDir, harnessEngineName+".md")
	if err := results.WriteJSON(jsonPath); err != nil {
		t.Fatalf("writing %s: %v", jsonPath, err)
	}
	if err := os.WriteFile(mdPath, []byte(results.Markdown()), 0o644); err != nil { //nolint:gosec // results files are reviewer-readable artifacts, not secrets
		t.Fatalf("writing %s: %v", mdPath, err)
	}
	t.Logf("wrote %s and %s", jsonPath, mdPath)

	for _, kp := range harnessKillPointOrder {
		kpr, ok := results.KillPoints[kp]
		if !ok {
			t.Errorf("missing results for kill point %s", kp)
			continue
		}
		t.Logf("%s: %d runs, %d passes, %d failures", kp, kpr.Runs, kpr.Passes, kpr.Failures)
		for _, rec := range kpr.Records {
			if !rec.Pass {
				t.Errorf("%s iteration %d (seed %d): failed invariant %s: %s", kp, rec.Iteration, rec.Seed, rec.FailedInvariant, rec.Detail)
			}
		}
	}
}
