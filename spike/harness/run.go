package harness

import (
	"context"
	"fmt"
	"hash/fnv"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/onrise-factory/runtime/spike/fakegithub/ghlog"
)

// RunParams configures one orchestration run (Run) or one replayed attempt
// (RunOne): the engine under test, how many iterations per kill point, the
// base seed, and the paths to the three binaries the orchestrator spawns
// as separate OS processes -- itself (re-exec'd in child mode as the
// runtime-under-test), the fake agent, and the fake GitHub server.
type RunParams struct {
	Engine        string
	Iterations    int
	Seed          int64
	Binary        string
	AgentBinary   string
	GitHubBinary  string
	EngineVersion string
	Commit        string
}

// Run drives p.Engine through every kill point K1..K7, p.Iterations times
// each, restarting after every kill and checking all five invariants, and
// returns the aggregated Results (AC3, AC6, AC7).
func Run(ctx context.Context, p RunParams) (*Results, error) {
	results := &Results{
		Engine:        p.Engine,
		EngineVersion: p.EngineVersion,
		Commit:        p.Commit,
		Seed:          p.Seed,
		Iterations:    p.Iterations,
		KillPoints:    map[string]KillPointResult{},
	}

	for _, kp := range killPointOrder {
		kpr := KillPointResult{}
		for i := 1; i <= p.Iterations; i++ {
			rec, err := runOneAttempt(ctx, p, KillPoint(kp), i)
			if err != nil {
				return nil, fmt.Errorf("kill point %s iteration %d: %w", kp, i, err)
			}
			kpr.Runs++
			if rec.Pass {
				kpr.Passes++
			} else {
				kpr.Failures++
			}
			kpr.Records = append(kpr.Records, *rec)
		}
		results.KillPoints[kp] = kpr
	}
	return results, nil
}

// RunOne replays exactly one (killPoint, iteration) pair against the same
// seed p.Seed would have driven inside Run, reproducing the same derived
// seed and so the same outcome (AC12).
func RunOne(ctx context.Context, p RunParams, kp KillPoint, iteration int) (*RunRecord, error) {
	return runOneAttempt(ctx, p, kp, iteration)
}

// deriveSeed turns (base, kp, iteration) into one deterministic derived
// seed: the same triple always reproduces the same seed, which is what
// makes replay (AC12) exact.
func deriveSeed(base int64, kp KillPoint, iteration int) int64 {
	h := fnv.New64a()
	_, _ = fmt.Fprintf(h, "%d:%s:%d", base, kp, iteration)
	return int64(h.Sum64()) //nolint:gosec // a deterministic seed derived from a hash, not a security-sensitive value
}

// BuildBinary compiles the Go package at importPath into destDir, named
// after the package's last path element, for a caller (cmd/recovery's
// parent mode, or this package's own tests) that needs a real, separate
// OS process to spawn and kill.
func BuildBinary(importPath, destDir string) (string, error) {
	binPath := filepath.Join(destDir, filepath.Base(importPath))
	cmd := exec.Command("go", "build", "-o", binPath, importPath) //nolint:gosec // importPath is a harness-controlled Go package path, never external input
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("go build %s: %w: %s", importPath, err, out)
	}
	return binPath, nil
}

// childFlags are the flags one spawn of the runtime-under-test process
// (spike/cmd/recovery, run with -runtime-under-test) is given.
type childFlags struct {
	engine, home, worktree, githubAddr, agentBinary string
	action                                          string // start|resume|approve|cancel
	runID, step, attemptID                          string
	gate, approver                                  string
	approved                                        bool
}

func (f childFlags) args() []string {
	args := []string{
		"-runtime-under-test",
		"-engine=" + f.engine,
		"-home=" + f.home,
		"-worktree=" + f.worktree,
		"-github-addr=" + f.githubAddr,
		"-agent-binary=" + f.agentBinary,
		"-action=" + f.action,
		"-run-id=" + f.runID,
		"-step=" + f.step,
		"-attempt-id=" + f.attemptID,
	}
	if f.action == "approve" {
		args = append(args, "-gate="+f.gate, "-approver="+f.approver, fmt.Sprintf("-approved=%v", f.approved))
	}
	return args
}

func startChild(ctx context.Context, binary string, f childFlags) (*AnnouncingProcess, error) {
	cmd := exec.CommandContext(ctx, binary, f.args()...) //nolint:gosec // binary is the harness-built recovery binary; args are harness-controlled flags, never external input
	return StartAnnouncingProcess(cmd)
}

// runChildKilledAt starts the runtime-under-test, Acks every kill-point
// announcement that is not target, and sends it a real SIGKILL -- not a
// race, a rendezvous, per Announcer's ack-channel doc -- the instant it
// announces target, while it is still blocked there. It returns the
// instant the kill was sent, the anchor runRestartTrackingStatus's
// latency measurement and CheckI4 both measure from.
func runChildKilledAt(ctx context.Context, binary string, f childFlags, target KillPoint) (time.Time, error) {
	ap, err := startChild(ctx, binary, f)
	if err != nil {
		return time.Time{}, err
	}

	var killAt time.Time
	killed := false
	for {
		ev, ok, err := ap.Events.Next()
		if err != nil {
			_ = ap.Wait()
			return time.Time{}, fmt.Errorf("reading announcements (action %s): %w", f.action, err)
		}
		if !ok {
			break
		}
		if ev.KillPoint == "" {
			continue
		}
		if ev.KillPoint == string(target) {
			killAt = time.Now()
			if err := ap.Kill(); err != nil {
				_ = ap.Wait()
				return time.Time{}, fmt.Errorf("sending SIGKILL (action %s, target %s): %w", f.action, target, err)
			}
			killed = true
			break
		}
		if err := ap.Ack(); err != nil {
			_ = ap.Wait()
			return time.Time{}, fmt.Errorf("acking past %s (action %s): %w", ev.KillPoint, f.action, err)
		}
	}
	_ = ap.Wait() // the kill makes this an expected non-nil error; nothing to assert on.

	if !killed {
		return time.Time{}, fmt.Errorf("child (action %s) exited before ever announcing %s", f.action, target)
	}
	return killAt, nil
}

// runChildToCompletion starts the runtime-under-test, Acks every
// kill-point announcement so it runs uninterrupted, and waits for a
// normal exit -- used to drive a run to waiting_approval before a second,
// killed child exercises K6/K7.
func runChildToCompletion(ctx context.Context, binary string, f childFlags) error {
	ap, err := startChild(ctx, binary, f)
	if err != nil {
		return err
	}
	for {
		ev, ok, err := ap.Events.Next()
		if err != nil {
			_ = ap.Wait()
			return fmt.Errorf("reading announcements (action %s): %w", f.action, err)
		}
		if !ok {
			break
		}
		if ev.KillPoint == "" {
			continue
		}
		if err := ap.Ack(); err != nil {
			_ = ap.Wait()
			return fmt.Errorf("acking past %s (action %s): %w", ev.KillPoint, f.action, err)
		}
	}
	if err := ap.Wait(); err != nil {
		return fmt.Errorf("child (action %s) failed: %w", f.action, err)
	}
	return nil
}

// runRestartTrackingStatus starts the restarted runtime-under-test (the
// resume action), Acking every kill-point announcement it passes through
// on its way back to completion, and concurrently runs CheckI4 against
// the status events it reports on fd 3 as they arrive in real time. It
// waits for the process to fully exit before returning, so callers never
// check I1/I2/I3/I5 against state the resumed process has not finished
// writing yet, even though CheckI4 itself may already have observed
// recovery (a status announcement) before that.
func runRestartTrackingStatus(ctx context.Context, binary string, f childFlags, killAt time.Time) (latencyMS int64, i4ok bool, i4detail string, err error) {
	ap, err := startChild(ctx, binary, f)
	if err != nil {
		return 0, false, "", err
	}

	statusCh := make(chan string, 16)
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		for {
			ev, ok, err := ap.Events.Next()
			if err != nil || !ok {
				return
			}
			if ev.KillPoint != "" {
				// Acked synchronously, before the next Next() call, so
				// Wait() (which closes the ack channel) never races
				// ahead of an Ack this process is still owed: see
				// readerDone below.
				_ = ap.Ack()
				continue
			}
			if ev.Status != "" {
				statusCh <- ev.Status
			}
		}
	}()

	var sawStatus bool
	var firstStatusAt time.Time
	poll := func() (string, error) {
		select {
		case s := <-statusCh:
			if !sawStatus {
				sawStatus = true
				firstStatusAt = time.Now()
			}
			return s, nil
		default:
			return "", nil
		}
	}

	i4Done := make(chan struct{})
	var i4OkLocal bool
	var i4DetailLocal string
	go func() {
		i4OkLocal, i4DetailLocal = CheckI4(poll, I4Timeout)
		close(i4Done)
	}()

	// The reader reaching EOF means the child closed fd 3, which only
	// happens when it has fully exited (every event, and every Ack it is
	// owed, already handled) -- only then is it safe to call Wait(),
	// whose ack.Close() would otherwise race a still-pending Ack and
	// deliver the child a premature EOF on its own ack read mid-flight.
	<-readerDone
	waitErr := ap.Wait()
	fallbackAt := time.Now()
	finalStatus := "succeeded"
	if waitErr != nil {
		finalStatus = "failed"
	}
	select {
	case statusCh <- finalStatus:
	default:
	}
	<-i4Done

	latencyAt := fallbackAt
	if sawStatus {
		latencyAt = firstStatusAt
	}
	return latencyAt.Sub(killAt).Milliseconds(), i4OkLocal, i4DetailLocal, nil
}

// runOneAttempt drives one (killPoint, iteration) attempt end to end: a
// fresh ONRISE_HOME-shaped temp directory, a fresh fake GitHub process,
// the runtime-under-test killed at killPoint (via an uninterrupted Start
// first, for K6/K7), a restart tracked for I4 and latency, and all five
// invariant checks against the resulting on-disk state.
func runOneAttempt(ctx context.Context, p RunParams, kp KillPoint, iteration int) (*RunRecord, error) {
	seed := deriveSeed(p.Seed, kp, iteration)

	home, err := os.MkdirTemp("", "recovery-home-")
	if err != nil {
		return nil, err
	}
	// Deferred in this order so os.RemoveAll (LIFO: runs last) never
	// deletes procs.json out from under KillLeftoverProcesses (runs
	// first): a safety net on top of whatever the child processes' own
	// cleanup already did, so a process recorded under home never
	// outlives this function, on any return path -- success, an
	// invariant failure, or an error partway through the attempt.
	defer func() { _ = os.RemoveAll(home) }()
	defer func() { _ = KillLeftoverProcesses(ProcsPath(home), 5*time.Second) }()

	worktreeDir := filepath.Join(home, "worktree")
	if err := os.MkdirAll(worktreeDir, 0o750); err != nil {
		return nil, err
	}

	addr, logPath, stopGitHub, err := startFakeGitHub(ctx, p.GitHubBinary, home)
	if err != nil {
		return nil, err
	}
	defer stopGitHub()

	f := childFlags{
		engine:      p.Engine,
		home:        home,
		worktree:    worktreeDir,
		githubAddr:  addr,
		agentBinary: p.AgentBinary,
		runID:       fmt.Sprintf("run-%d", seed),
		step:        string(kp),
		attemptID:   fmt.Sprintf("attempt-%d", seed),
	}

	var killAt time.Time
	switch kp {
	case "K1", "K2", "K3", "K4", "K5":
		f.action = "start"
		killAt, err = runChildKilledAt(ctx, p.Binary, f, kp)
	case "K6":
		startF := f
		startF.action = "start"
		if err = runChildToCompletion(ctx, p.Binary, startF); err != nil {
			return nil, fmt.Errorf("uninterrupted start before K6: %w", err)
		}
		f.action = "approve"
		f.gate = "g1"
		f.approver = "alice"
		f.approved = true
		killAt, err = runChildKilledAt(ctx, p.Binary, f, kp)
	case "K7":
		startF := f
		startF.action = "start"
		if err = runChildToCompletion(ctx, p.Binary, startF); err != nil {
			return nil, fmt.Errorf("uninterrupted start before K7: %w", err)
		}
		f.action = "cancel"
		killAt, err = runChildKilledAt(ctx, p.Binary, f, kp)
	default:
		return nil, fmt.Errorf("unknown kill point %q", kp)
	}
	if err != nil {
		return nil, fmt.Errorf("killing at %s: %w", kp, err)
	}

	resumeF := f
	resumeF.action = "resume"
	latencyMS, i4ok, i4detail, err := runRestartTrackingStatus(ctx, p.Binary, resumeF, killAt)
	if err != nil {
		return nil, fmt.Errorf("restart after %s: %w", kp, err)
	}

	rec, err := checkAllInvariants(home, worktreeDir, logPath, iteration, seed, latencyMS, i4ok, i4detail)
	if err != nil {
		return nil, err
	}
	return rec, nil
}

// checkAllInvariants runs I1..I5 against one attempt's on-disk state and
// builds its RunRecord, recording an explicit result for every invariant
// (AC3) and the first-failing one (in I1..I5 order) as the record's
// overall outcome.
func checkAllInvariants(home, worktreeDir, logPath string, iteration int, seed, latencyMS int64, i4ok bool, i4detail string) (*RunRecord, error) {
	ghLog, err := ghlog.Open(logPath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = ghLog.Close() }()
	i1ok, i1detail := CheckI1(ghLog)

	base, result, err := LoadCommits(home)
	if err != nil {
		return nil, fmt.Errorf("loading commits for I2: %w", err)
	}
	i2ok, i2detail := CheckI2(worktreeDir, base, result, false)

	i3ok, i3detail := CheckI3(home)

	i5ok, i5detail := CheckI5(ProcsPath(home))

	results := map[string]bool{"I1": i1ok, "I2": i2ok, "I3": i3ok, "I4": i4ok, "I5": i5ok}
	details := map[string]string{"I1": i1detail, "I2": i2detail, "I3": i3detail, "I4": i4detail, "I5": i5detail}

	pass := true
	failedInvariant := ""
	failDetail := ""
	for _, inv := range []string{"I1", "I2", "I3", "I4", "I5"} {
		if !results[inv] {
			pass = false
			if failedInvariant == "" {
				failedInvariant = inv
				failDetail = details[inv]
			}
		}
	}

	return &RunRecord{
		Iteration:        iteration,
		Seed:             seed,
		Pass:             pass,
		FailedInvariant:  failedInvariant,
		Detail:           failDetail,
		Restarted:        true,
		RestartLatencyMS: latencyMS,
		InvariantResults: results,
	}, nil
}

// startFakeGitHub reserves a free loopback port, starts binary bound to
// it with its log under home, and waits for it to come up, returning the
// address (with an http:// prefix, ready for Env.GitHubAddr), the on-disk
// log path, and a stop function.
func startFakeGitHub(ctx context.Context, binary, home string) (addr, logPath string, stop func(), err error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", "", nil, err
	}
	rawAddr := l.Addr().String()
	if err := l.Close(); err != nil {
		return "", "", nil, err
	}

	logPath = filepath.Join(home, "fakegithub.log.jsonl")
	cmd := exec.CommandContext(ctx, binary, "-addr="+rawAddr, "-log="+logPath) //nolint:gosec // binary is the harness-built fakegithub binary; rawAddr/logPath are harness-controlled
	if err := cmd.Start(); err != nil {
		return "", "", nil, err
	}
	stop = func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }

	if err := waitForFakeGitHub(rawAddr); err != nil {
		stop()
		return "", "", nil, err
	}
	return "http://" + rawAddr, logPath, stop, nil
}

func waitForFakeGitHub(addr string) error {
	deadline := time.Now().Add(2 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		resp, err := http.Get("http://" + addr + "/comments") //nolint:gosec // addr is a loopback address this process just reserved
		if err == nil {
			_ = resp.Body.Close()
			return nil
		}
		lastErr = err
		time.Sleep(10 * time.Millisecond)
	}
	return fmt.Errorf("fakegithub at %s never came up: %w", addr, lastErr)
}
