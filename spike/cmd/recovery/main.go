// Command recovery is both the orchestrator a person runs and the generic
// "runtime-under-test" it spawns to drive one Engine through the recovery
// harness's kill points: see spike/harness's package doc for the harness
// itself, and verification.md's "CLI contract for black-box tests" for
// this binary's frozen flags, exit codes and output formats.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/onrise-factory/runtime/spike/harness"
	_ "github.com/onrise-factory/runtime/spike/harness/stub" // registers "stub", "stub-missing-marker", "stub-double-approval", "stub-leaked-child"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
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

	return runParent(*engine, *iterations, *seed, provided["seed"], *out, stdout, stderr)
}

type childConfig struct {
	engine, home, worktree, githubAddr, agentBinary string
	action                                          string
	runID, step, attemptID                          string
	gate, approver                                  string
	approved                                        bool
}

// runChild dispatches one Start/Resume/Approve/Cancel call for the
// registered engine named in cfg, over the fd-3/fd-4 rendezvous protocol
// harness.StartAnnouncingProcess wires into this process's inherited
// file descriptors (see harness.Announcer's doc). This mode is never a
// supported public interface -- only the parent re-execs itself into it.
func runChild(cfg childConfig, stderr io.Writer) int {
	fd3 := os.NewFile(3, "fd3")
	fd4 := os.NewFile(4, "fd4")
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

	e, ok := harness.Lookup(cfg.engine)
	if !ok {
		fmt.Fprintf(stderr, "recovery: unknown engine %q\n", cfg.engine) //nolint:errcheck // best-effort diagnostic to the parent's captured stderr
		return 2
	}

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
	default:
		fmt.Fprintf(stderr, "recovery: unknown action %q\n", cfg.action) //nolint:errcheck // best-effort diagnostic
		return 2
	}

	_ = fd3.Close()
	_ = fd4.Close()
	if err != nil {
		fmt.Fprintf(stderr, "recovery: action %q on engine %q failed: %v\n", cfg.action, cfg.engine, err) //nolint:errcheck // best-effort diagnostic
		return 1
	}
	return 0
}

func runParent(engine string, iterations int, seed int64, seedProvided bool, out string, stdout, stderr io.Writer) int {
	fmt.Fprintln(stderr, "recovery: parent mode not yet implemented") //nolint:errcheck // best-effort diagnostic to the user's terminal
	return 1
}

func runReplay(engine string, seed int64, iteration int, killpoint string, stdout, stderr io.Writer) int {
	fmt.Fprintln(stderr, "recovery: replay mode not yet implemented") //nolint:errcheck // best-effort diagnostic to the user's terminal
	return 1
}
