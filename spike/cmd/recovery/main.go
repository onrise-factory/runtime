// Command recovery is both the orchestrator a person runs and the generic
// "runtime-under-test" it spawns to drive one Engine through the recovery
// harness's kill points: see spike/harness's package doc for the harness
// itself, and verification.md's "CLI contract for black-box tests" for
// this binary's frozen flags, exit codes and output formats.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"runtime/debug"
	"syscall"
	"time"

	"github.com/onrise-factory/runtime/internal/testkit/fakeagent"
	"github.com/onrise-factory/runtime/internal/testkit/fakegithub"
	_ "github.com/onrise-factory/runtime/spike/dbos" // registers "dbos" (P0-06)
	"github.com/onrise-factory/runtime/spike/harness"
	harnessstub "github.com/onrise-factory/runtime/spike/harness/stub" // registers "stub", "stub-missing-marker", "stub-double-approval", "stub-leaked-child"
	_ "github.com/onrise-factory/runtime/spike/sqlitesm"               // registers "sqlitesm"
)

var validKillPoints = map[string]bool{"K1": true, "K2": true, "K3": true, "K4": true, "K5": true, "K6": true, "K7": true}

// main dispatches on argv0 before anything else: the recovery binary plays
// the fakeagent or fakegithub role itself when a copy of it is invoked
// under that name (see prepareFakes), so a run never needs those binaries
// built separately, and never needs a Go toolchain or this module's
// source at runtime -- only the already-built recovery binary itself.
func main() {
	switch filepath.Base(os.Args[0]) {
	case "fakeagent":
		os.Exit(fakeagent.Run(os.Args[1:], os.Stdout))
	case "fakegithub":
		os.Exit(fakegithub.Run(os.Args[1:], os.Stdout, os.Stderr))
	default:
		os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
	}
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("recovery", flag.ContinueOnError)
	fs.SetOutput(stderr)

	runtimeUnderTest := fs.Bool("runtime-under-test", false, "internal: run as the child runtime-under-test process, never invoked directly")
	engine := fs.String("engine", "", "registered engine name")
	iterations := fs.Int("iterations", 50, "runs per kill point, applied to all of K1-K7")
	seed := fs.Int64("seed", 0, "base seed; iteration n at kill point K derives its own seed from (seed, K, n)")
	out := fs.String("out", "spike/results", "directory results are written to")
	iteration := fs.Int("iteration", 0, "replay mode: the iteration to replay (with -killpoint and -seed)")
	killpoint := fs.String("killpoint", "", "replay mode: the kill point to replay (with -iteration and -seed)")

	home := fs.String("home", "", "child mode: ONRISE_HOME-shaped directory for this attempt")
	worktree := fs.String("worktree", "", "child mode: worktree directory")
	githubAddr := fs.String("github-addr", "", "child mode: fake GitHub server base URL")
	agentBinary := fs.String("agent-binary", "", "child mode: path to the fakeagent binary")
	action := fs.String("action", "", "child mode: start|resume|approve|cancel")
	runID := fs.String("run-id", "", "child mode: RunSpec.RunID")
	step := fs.String("step", "", "child mode: RunSpec.Step")
	attemptID := fs.String("attempt-id", "", "child mode: RunSpec.AttemptID")
	gate := fs.String("gate", "", "child mode: ApprovalDecision.Gate (action=approve)")
	approver := fs.String("approver", "", "child mode: ApprovalDecision.Approver (action=approve)")
	approved := fs.Bool("approved", false, "child mode: ApprovalDecision.Approved (action=approve)")

	if err := fs.Parse(args); err != nil {
		return 2
	}

	if *runtimeUnderTest {
		return runChild(childConfig{
			engine: *engine, home: *home, worktree: *worktree, githubAddr: *githubAddr,
			agentBinary: *agentBinary, action: *action, runID: *runID, step: *step,
			attemptID: *attemptID, gate: *gate, approver: *approver, approved: *approved,
		}, stderr)
	}

	provided := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { provided[f.Name] = true })
	if provided["iteration"] || provided["killpoint"] {
		if !provided["seed"] || !provided["iteration"] || !provided["killpoint"] {
			fmt.Fprintln(stderr, "recovery: replay mode requires -seed, -iteration and -killpoint together") //nolint:errcheck // best-effort diagnostic to the user's terminal
			return 2
		}
		return runReplay(*engine, *seed, *iteration, *killpoint, stdout, stderr)
	}

	return runParent(*engine, *iterations, *seed, provided["seed"], *out, stdout, stderr, time.Now)
}

type childConfig struct {
	engine, home, worktree, githubAddr, agentBinary string
	action                                          string
	runID, step, attemptID                          string
	gate, approver                                  string
	approved                                        bool
}

var validActions = map[string]bool{"start": true, "resume": true, "approve": true, "cancel": true}

// runChild dispatches one Start/Resume/Approve/Cancel call for the
// registered engine named in cfg, over the fd-3/fd-4 rendezvous protocol
// harness.StartAnnouncingProcess wires into this process's inherited
// file descriptors (see harness.Announcer's doc). This mode is never a
// supported public interface -- only the parent re-execs itself into it.
//
// Every early-exit check -- the harness.AnnouncingFDsEnv marker, the
// engine, the action -- runs before fd 3 or fd 4 is ever wrapped in an
// *os.File, and fd3/fd4 are closed on every return path after that via
// defer, not just the one that used to fall through to the bottom of the
// function. A process that reaches this function any other way than
// through harness.StartAnnouncingProcess (an in-process test calling
// run() directly, say) does not have fd 3 or fd 4 wired up as the pipe
// ends this expects; wrapping whatever those fd numbers happen to be
// there -- in the Go runtime's own epoll fd's case -- and letting the
// wrapper become unreachable hands that fd to the garbage collector's
// finalizer to close, crashing the netpoller. The marker is the one
// signal that distinguishes the two.
func runChild(cfg childConfig, stderr io.Writer) int {
	if os.Getenv(harness.AnnouncingFDsEnv) != "1" {
		fmt.Fprintln(stderr, "recovery: child mode must be started by the parent process, not invoked directly") //nolint:errcheck // best-effort diagnostic
		return 2
	}
	e, ok := harness.Lookup(cfg.engine)
	if !ok {
		fmt.Fprintf(stderr, "recovery: unknown engine %q\n", cfg.engine) //nolint:errcheck // best-effort diagnostic to the parent's captured stderr
		return 2
	}
	if !validActions[cfg.action] {
		fmt.Fprintf(stderr, "recovery: unknown action %q\n", cfg.action) //nolint:errcheck // best-effort diagnostic
		return 2
	}
	if err := checkAnnouncingFDs(); err != nil {
		fmt.Fprintf(stderr, "recovery: %v\n", err) //nolint:errcheck // best-effort diagnostic
		return 2
	}

	fd3 := os.NewFile(3, "fd3")
	fd4 := os.NewFile(4, "fd4")
	defer func() { _ = fd3.Close() }()
	defer func() { _ = fd4.Close() }()
	ann := harness.NewAnnouncerWithAck(fd3, fd4)
	env := &harness.Env{
		Home:        cfg.home,
		WorktreeDir: cfg.worktree,
		GitHubAddr:  cfg.githubAddr,
		AgentBinary: cfg.agentBinary,
		Announce:    ann.Announce,
		Status:      ann.Status,
	}
	spec := harness.RunSpec{RunID: cfg.runID, Step: cfg.step, AttemptID: cfg.attemptID}

	var err error
	switch cfg.action {
	case "start":
		err = e.Start(context.Background(), env, spec)
	case "resume":
		err = e.Resume(context.Background(), env, spec)
	case "approve":
		decision := harness.ApprovalDecision{Gate: cfg.gate, Attempt: spec.AttemptID, Approver: cfg.approver, Approved: cfg.approved}
		err = e.Approve(context.Background(), env, decision)
	case "cancel":
		err = e.Cancel(context.Background(), env, spec)
	}

	if err != nil {
		fmt.Fprintf(stderr, "recovery: action %q on engine %q failed: %s\n", cfg.action, cfg.engine, childFailureCause(err)) //nolint:errcheck // best-effort diagnostic
		return 1
	}
	return 0
}

// childFailureCause reduces err to a diagnostic safe for runChild to
// write to this child's captured stderr -- spike/harness/run.go's
// classifyChildStderr later reads that stderr from a less-trusted
// position (this process has already exited, possibly having run
// arbitrary agent code) and must never be handed err's own %v text
// verbatim, since a real Engine implementation's error can carry a
// path, a secret or a control character. The one case this recognizes,
// via errors.Is rather than any text match, is the stub engine's own
// validEnvHome check (spike/harness/stub/common.go) rejecting env.Home
// before ever touching a state file: that failure is common enough (a
// misconfigured child invocation) and safe enough (ErrInvalidHome's own
// text never embeds env.Home) to deserve a fixed, literal label of its
// own, "invalid-home", instead of collapsing into the same generic
// shape as every other action failure. Anything else falls back to
// err's own %v text, exactly as before this diagnostic existed.
func childFailureCause(err error) string {
	if errors.Is(err, harnessstub.ErrInvalidHome) {
		return "invalid-home"
	}
	return fmt.Sprintf("%v", err)
}

// checkAnnouncingFDs is the second check behind the AnnouncingFDsEnv
// marker: the marker alone is only this process's environment, which
// could in principle be set without the fds it describes actually being
// there (a hand-built env, a future test, a bug elsewhere) -- so this
// confirms with fstat, not assumption, that fd 3 and fd 4 are actually
// open and are pipes/FIFOs, the one thing harness.StartAnnouncingProcess
// ever wires into those two fd numbers, before runChild wraps either one
// in an *os.File. Anything else -- closed, or a regular file, socket or
// a console inherited some other way -- fails this check.
func checkAnnouncingFDs() error {
	for _, fd := range [2]int{3, 4} {
		var st syscall.Stat_t
		if err := syscall.Fstat(fd, &st); err != nil {
			return fmt.Errorf("fd %d is not open (child mode must be started by the parent process): %w", fd, err)
		}
		if st.Mode&syscall.S_IFMT != syscall.S_IFIFO {
			return fmt.Errorf("fd %d is not a pipe (child mode must be started by the parent process)", fd)
		}
	}
	return nil
}

// runParent is the default mode: build the fakes, drive harness.Run over
// every kill point for -iterations each, and write the JSON+Markdown
// results files (AC3, AC6, AC13's own timing is measured by the caller
// invoking this binary, not by this function).
func runParent(engine string, iterations int, seed int64, seedProvided bool, out string, stdout, stderr io.Writer, now func() time.Time) int {
	if engine == "" {
		fmt.Fprintln(stderr, "recovery: -engine is required") //nolint:errcheck // best-effort diagnostic to the user's terminal
		return 2
	}
	if _, ok := harness.Lookup(engine); !ok {
		fmt.Fprintf(stderr, "recovery: unknown engine %q\n", engine) //nolint:errcheck // best-effort diagnostic
		return 2
	}
	if iterations <= 0 {
		fmt.Fprintln(stderr, "recovery: -iterations must be positive") //nolint:errcheck // best-effort diagnostic
		return 2
	}
	if !seedProvided {
		seed = rand.Int63() //nolint:gosec // a seed for reproducible test iteration, not a security-sensitive value
	}
	fmt.Fprintf(stdout, "seed=%d\n", seed) //nolint:errcheck // best-effort progress output to the user's terminal

	// Taken here, before harness.Run (which can run for a long time
	// across every kill point and iteration), not after: verification.md
	// pins the results filename's date to when the run starts, so a run
	// that crosses midnight UTC still keeps one filename throughout.
	date := now().UTC().Format("20060102")

	buildDir, err := os.MkdirTemp("", "recovery-build-")
	if err != nil {
		fmt.Fprintf(stderr, "recovery: %v\n", err) //nolint:errcheck // best-effort diagnostic
		return 1
	}
	defer func() { _ = os.RemoveAll(buildDir) }()

	agentBin, githubBin, err := prepareFakes(buildDir)
	if err != nil {
		fmt.Fprintf(stderr, "recovery: %v\n", err) //nolint:errcheck // best-effort diagnostic
		return 1
	}

	p := harness.RunParams{
		Engine:        engine,
		Iterations:    iterations,
		Seed:          seed,
		Binary:        os.Args[0],
		AgentBinary:   agentBin,
		GitHubBinary:  githubBin,
		EngineVersion: engine,
		Commit:        gitCommit(),
	}
	results, err := harness.Run(context.Background(), p)
	if err != nil {
		fmt.Fprintf(stderr, "recovery: %v\n", err) //nolint:errcheck // best-effort diagnostic
		return 1
	}

	if err := os.MkdirAll(out, 0o750); err != nil {
		fmt.Fprintf(stderr, "recovery: %v\n", err) //nolint:errcheck // best-effort diagnostic
		return 1
	}
	jsonPath, mdPath := resultsFilePaths(out, engine, date)
	if err := results.WriteJSON(jsonPath); err != nil {
		fmt.Fprintf(stderr, "recovery: %v\n", err) //nolint:errcheck // best-effort diagnostic
		return 1
	}
	if err := os.WriteFile(mdPath, []byte(results.Markdown()), 0o644); err != nil { //nolint:gosec // results files are committed, reviewer-readable artifacts, not secrets
		fmt.Fprintf(stderr, "recovery: %v\n", err) //nolint:errcheck // best-effort diagnostic
		return 1
	}
	fmt.Fprintf(stdout, "wrote %s and %s\n", jsonPath, mdPath) //nolint:errcheck // best-effort progress output

	return 0
}

// runReplay reproduces exactly one (seed, killpoint, iteration) attempt
// and prints the pinned REPLAY line (AC12; verification.md's "Replay
// output" section).
func runReplay(engine string, seed int64, iteration int, killpoint string, stdout, stderr io.Writer) int {
	if engine == "" {
		fmt.Fprintln(stderr, "recovery: -engine is required") //nolint:errcheck // best-effort diagnostic
		return 2
	}
	if _, ok := harness.Lookup(engine); !ok {
		fmt.Fprintf(stderr, "recovery: unknown engine %q\n", engine) //nolint:errcheck // best-effort diagnostic
		return 2
	}
	if !validKillPoints[killpoint] {
		fmt.Fprintf(stderr, "recovery: unknown -killpoint %q, want one of K1..K7\n", killpoint) //nolint:errcheck // best-effort diagnostic
		return 2
	}

	buildDir, err := os.MkdirTemp("", "recovery-build-")
	if err != nil {
		fmt.Fprintf(stderr, "recovery: %v\n", err) //nolint:errcheck // best-effort diagnostic
		return 1
	}
	defer func() { _ = os.RemoveAll(buildDir) }()

	agentBin, githubBin, err := prepareFakes(buildDir)
	if err != nil {
		fmt.Fprintf(stderr, "recovery: %v\n", err) //nolint:errcheck // best-effort diagnostic
		return 1
	}

	p := harness.RunParams{
		Engine:       engine,
		Seed:         seed,
		Binary:       os.Args[0],
		AgentBinary:  agentBin,
		GitHubBinary: githubBin,
	}
	rec, err := harness.RunOne(context.Background(), p, harness.KillPoint(killpoint), iteration)
	if err != nil {
		fmt.Fprintf(stderr, "recovery: %v\n", err) //nolint:errcheck // best-effort diagnostic
		return 1
	}

	failedInvariant := rec.FailedInvariant
	if failedInvariant == "" {
		failedInvariant = "-"
	}
	fmt.Fprintf(stdout, "REPLAY killpoint=%s iteration=%d seed=%d pass=%v failed_invariant=%s detail=%s\n", //nolint:errcheck // this line is the command's documented output
		killpoint, iteration, rec.Seed, rec.Pass, failedInvariant, rec.Detail)
	return 0
}

// prepareFakes places two copies of the already-running recovery binary
// into destDir, named fakeagent and fakegithub, so harness.Run can spawn
// them under those names and have main's argv0 dispatch route them to
// fakeagent.Run / fakegithub.Run. This never shells out to go build or go
// run: the shipped CLI path must work from a bare recovery binary alone,
// with no module source or Go toolchain available at runtime (unlike
// harness.BuildBinary, which test TestMains may still use to build their
// own helper binaries from source).
func prepareFakes(destDir string) (agentBin, githubBin string, err error) {
	self, err := os.Executable()
	if err != nil {
		return "", "", fmt.Errorf("locate running binary: %w", err)
	}
	agentBin, err = copyBinary(self, filepath.Join(destDir, "fakeagent"))
	if err != nil {
		return "", "", err
	}
	githubBin, err = copyBinary(self, filepath.Join(destDir, "fakegithub"))
	if err != nil {
		return "", "", err
	}
	return agentBin, githubBin, nil
}

// copyBinary places a copy of (or, failing that, a hard link to) src at
// dst, executable, and returns dst. A hard link is tried first since it
// is instant and avoids doubling disk usage for what is typically a
// multi-megabyte binary; it is expected to fail whenever destDir is on a
// different filesystem than src (e.g. a build on one volume, -out
// pointing at a tmpfs on another), so copyBinary falls back to a real
// byte-for-byte copy in that case.
func copyBinary(src, dst string) (string, error) {
	if err := os.Link(src, dst); err == nil {
		return dst, nil
	}
	in, err := os.Open(src) //nolint:gosec // src is this process's own executable path from os.Executable, not external input
	if err != nil {
		return "", err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o700) //nolint:gosec // dst is a fresh file under our own temp build dir; executable bits are required to run it
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(out, in); err != nil { //nolint:gosec // bounded by src's own size: this process's executable, not attacker-controlled input
		_ = out.Close()
		return "", err
	}
	if err := out.Close(); err != nil {
		return "", err
	}
	return dst, nil
}

// resultsFilePaths returns the JSON and Markdown paths one run's
// results are written to, named with engine and date (an already
// yyyymmdd-formatted UTC date, computed once by the caller at the
// instant the run started -- see runParent -- never re-derived here
// from the current time).
func resultsFilePaths(out, engine, date string) (jsonPath, mdPath string) {
	return filepath.Join(out, fmt.Sprintf("%s-%s.json", engine, date)),
		filepath.Join(out, fmt.Sprintf("%s-%s.md", engine, date))
}

// gitCommit returns the git SHA this binary was built from, read from
// the Go toolchain's own VCS stamping (runtime/debug.ReadBuildInfo's
// "vcs.revision" setting) -- never by shelling out to git in whatever
// directory happens to be the caller's current working directory,
// which could be a different repository, or no repository at all, and
// either way would report something other than this binary's own
// provenance. Returns "" if unknown: a `go run` or `go test` build, or
// one with VCS stamping disabled, carries no such setting.
func gitCommit() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	for _, s := range info.Settings {
		if s.Key == "vcs.revision" {
			return s.Value
		}
	}
	return ""
}
