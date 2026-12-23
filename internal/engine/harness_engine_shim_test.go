package engine_test

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/engine"
	"github.com/onrise-factory/runtime/internal/procs"
	"github.com/onrise-factory/runtime/internal/store/sqlite"
	"github.com/onrise-factory/runtime/spike/harness"
)

func TestShimRunAgent_TrackingFailureStopsAndReapsSpawn(t *testing.T) {
	for _, failLookup := range []bool{false, true} {
		name := "recording"
		if failLookup {
			name = "lookup"
		}
		t.Run(name, func(t *testing.T) { testShimTrackingFailure(t, failLookup) })
	}
}

func testShimTrackingFailure(t *testing.T, failLookup bool) {
	home := t.TempDir()
	worktree := filepath.Join(home, "worktree")
	if err := os.Mkdir(worktree, 0o700); err != nil {
		t.Fatal(err)
	}
	if !failLookup {
		if err := os.Mkdir(filepath.Join(home, "procs.json"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	bin, err := harness.BuildBinary("github.com/onrise-factory/runtime/internal/testkit/fakeagent/cmd/fakeagent", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	wrapper := filepath.Join(home, "agent-wrapper")
	script := fmt.Sprintf("#!/bin/sh\nexec %q \"$@\" -child-sleep=5s\n", bin)
	if err := os.WriteFile(wrapper, []byte(script), 0o700); err != nil { //nolint:gosec // executable fixture in private temporary directory
		t.Fatal(err)
	}
	var started *exec.Cmd
	start := func(env *harness.Env, dir string) (*exec.Cmd, *bufio.Scanner, error) {
		cmd, scanner, err := shimStartAgent(env, dir)
		started = cmd
		return cmd, scanner, err
	}
	t.Cleanup(func() {
		if started != nil && started.ProcessState == nil {
			_ = syscall.Kill(-started.Process.Pid, syscall.SIGKILL)
			_ = started.Wait()
		}
	})
	lookup := procs.DefaultLookup
	if failLookup {
		lookup = func(int) (procs.Identity, error) { return procs.Identity{}, errors.New("injected lookup failure") }
	}
	if err := shimRunAgentWithStart(&harness.Env{Home: home, AgentBinary: wrapper}, worktree, start, lookup); err == nil {
		t.Fatal("tracking failure was lost")
	}
	if started == nil {
		t.Fatal("agent was not started")
	}
	pid := started.Process.Pid
	if harness.ProcessGroupAlive(pid) {
		t.Fatalf("spawned group %d survived tracking failure", pid)
	}
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("leader %d was not reaped: %v", pid, err)
	}
}

// harnessEngineName is the name this package's shimEngine registers
// under, for harness.Lookup to find from the re-exec'd child process
// (runHarnessChild, harness_shim_test.go).
const harnessEngineName = "engine-adapter"

// harnessGate is the one gate every attempt the shim drives waits at:
// harness.Engine's own model has every attempt reach a single
// approval wait before finishing (Start's godoc: "at K5 once the run
// is waiting for approval"), mirroring spike/dbos's own Start, which
// unconditionally Recvs. An empty gate (no wait at all) is this
// package's own Engine's choice to support, not something the harness
// matrix exercises.
const harnessGate = "g1"

func init() {
	harness.Register(harnessEngineName, func() harness.Engine { return &shimEngine{} })
}

// shimEngine adapts *engine.Engine, this package's own production
// adapter, to harness.Engine, so spike/harness's K1-K7 recovery matrix
// (AC5/AC6) can drive it exactly as it drives any other registered
// engine. It carries no state of its own: harness.Run always re-execs a
// fresh child process per Start/Resume/Approve/Cancel call (spike/harness/
// run.go's startChild), so each method here opens its own core.Store and
// *engine.Engine against env.Home and closes them before returning —
// nothing survives in memory between calls, matching harness.Engine's
// own "never in-memory state from a prior process" requirement.
//
// This shim only translates harness.Env/RunSpec/ApprovalDecision calls
// into calls on this package's already-existing public API; it never
// synthesizes a result the adapter did not actually produce (design.md's
// "Orchestrator revision", item 2, "harness fidelity") — every Announce/
// Status call here reports a fact already true in core.Store or on disk.
type shimEngine struct{}

// openShim opens home's core.Store and this package's Engine, wiring a
// shimExecutor so the one step Start/Recover will run acts out
// Start's godoc (spawn the agent, edit+commit the worktree, post the
// GitHub comment, announce K2/K3/K4) from inside it. It also points
// this package's own step execution at env.WorktreeDir — the fixed
// path spike/harness's own orchestrator inspects for CheckI2 — instead
// of this package's default "<home>/worktrees/<runID>" scratch path,
// so the shim's core.Executor genuinely operates on core.StepInput.WorkDir
// rather than a second, harness-side path the adapter never sees (fix
// round 4, issue 4).
func openShim(ctx context.Context, env *harness.Env, run harness.RunSpec) (*engine.Engine, core.Store, error) {
	store, err := sqlite.Open(ctx, sqlite.WithRoot(env.Home))
	if err != nil {
		return nil, nil, err
	}
	eng, err := engine.Open(ctx, env.Home, store, &shimExecutor{env: env, run: run})
	if err != nil {
		return nil, nil, err
	}
	engine.SetWorkDirForTest(eng, func(string) string { return env.WorktreeDir })
	return eng, store, nil
}

func shimGetRun(ctx context.Context, store core.Store, runID string) (core.Run, error) {
	var run core.Run
	err := store.WithTx(ctx, func(tx core.StoreTx) error {
		var txErr error
		run, txErr = tx.GetRun(ctx, runID)
		return txErr
	})
	return run, err
}

func shimCreateRun(ctx context.Context, store core.Store, runID string) error {
	run := core.Run{ID: runID, Factory: "harness", State: core.RunQueued, CreatedAt: time.Now().UTC(), Version: 1}
	return store.WithTx(ctx, func(tx core.StoreTx) error { return tx.CreateRun(ctx, run) })
}

// awaitSettled polls store (the only way to observe this package's
// Engine from outside it) until runID's run reaches want or any
// terminal state, or timeout elapses. want itself, not merely
// RunWaitingApproval, has to be one of the stop conditions: after an
// uninterrupted approval (Resume following K6), the run is already
// sitting at RunWaitingApproval the instant this starts polling (it has
// been since the original Start) and needs to progress further, to
// RunSucceeded or RunFailed, once Recover's replay actually delivers
// the already-reserved decision to the blocked workflow -- stopping at
// the first observed RunWaitingApproval here, regardless of want,
// would report "settled" before that replay ever got a chance to run
// (fix round 4 pass 2, issue 4: this is what let the matrix observe a
// run stuck at RunWaitingApproval instead of RunSucceeded).
func awaitSettled(ctx context.Context, store core.Store, runID string, want core.RunState, timeout time.Duration) (core.Run, error) {
	deadline := time.Now().Add(timeout)
	for {
		run, err := shimGetRun(ctx, store, runID)
		if err != nil {
			return core.Run{}, err
		}
		if run.State == want || run.State.IsTerminal() {
			return run, nil
		}
		if time.Now().After(deadline) {
			return core.Run{}, fmt.Errorf("harness shim: run %s did not settle within %s (state=%s)", runID, timeout, run.State)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// reportSettled waits for runID to settle, requires its Store run state
// to be exactly want — not merely "settled to something", any terminal
// state included — and only then reports it over fd 3: Status(the
// state word) plus Announce(K5) if want is RunWaitingApproval (the
// state transition is already committed to core.Store before
// Announce's own ack-wait blocks, so a kill landing there is provably
// after it, not merely near it), or just Status(the state word)
// otherwise. core.RunState's own string values ("succeeded", "failed",
// "cancelled", "running", "waiting_approval") already match
// spike/harness's recoveredStatuses vocabulary, so no translation is
// needed. want is each caller's own exact postcondition for its kill
// point and action (fix round 4 pass 2, issue 4) — e.g. Start always
// wants RunWaitingApproval; Resume after an uninterrupted approval
// wants whatever that decision actually was (RunSucceeded or
// RunFailed). Any other observed state fails the iteration.
func reportSettled(ctx context.Context, env *harness.Env, store core.Store, runID string, want core.RunState) error {
	run, err := awaitSettled(ctx, store, runID, want, harness.I4Timeout)
	if err != nil {
		return err
	}
	if run.State != want {
		return fmt.Errorf("harness shim: run %s settled to state %q, want %q", runID, run.State, want)
	}
	if want == core.RunWaitingApproval {
		if err := env.Status(string(run.State)); err != nil {
			return err
		}
		return env.Announce(harness.KillPoint("K5"))
	}
	return env.Status(string(run.State))
}

// recordBaseCommitFromAdapter writes env.Home's base-commit record from
// what this package's own bookkeeping actually persisted for attemptID,
// read back after the fact -- never from the shim's own git-init return
// value or any other input the shim computed itself (cross-review pass
// 3, issue 1: adapter-owned evidence is read back from what the adapter
// persisted, after the adapter call). Called only from a hook that
// fires once eng.Start's own two writes (the Store's attempt intent and
// this package's own attemptRow) are already durably committed, so if
// the adapter never got that far, this is never called and no record
// exists for a later Resume to find.
func recordBaseCommitFromAdapter(ctx context.Context, eng *engine.Engine, env *harness.Env, attemptID string) error {
	baseCommit, err := engine.BaseCommitForAttemptForTest(ctx, eng, attemptID)
	if err != nil {
		return err
	}
	return harness.RecordCommits(env.Home, baseCommit, "")
}

// Start begins a new run: see harness.Engine.Start's godoc. The
// worktree-init happens first; it is harness-level bookkeeping,
// engine-neutral across every Engine implementation. The base-commit
// record and K1 itself, though, both happen from inside eng.Start, via
// the intent-recorded hook, at the exact instant the adapter's own two
// writes — the Store run's attempt intent and this package's own
// attemptRow — are durably committed (fix round 4, issue 4; cross-review
// pass 3, issue 1): K1 must mean "the adapter has recorded this
// attempt", not merely "the harness has set up a worktree for it", and
// the base commit recorded for the harness's own invariant checks must
// be the adapter's, not the shim's.
func (s *shimEngine) Start(ctx context.Context, env *harness.Env, run harness.RunSpec) error {
	baseCommit, err := shimInitWorktreeRepo(env.WorktreeDir)
	if err != nil {
		return err
	}

	eng, store, err := openShim(ctx, env, run)
	if err != nil {
		return err
	}
	defer func() { _ = eng.Close() }()

	if err := shimCreateRun(ctx, store, run.RunID); err != nil {
		return err
	}
	engine.SetIntentRecordedHookForTest(eng, func(_, attemptID string) error {
		if err := recordBaseCommitFromAdapter(ctx, eng, env, attemptID); err != nil {
			return err
		}
		return env.Announce(harness.KillPoint("K1"))
	})

	attempt := core.Attempt{ID: core.AttemptID(run.AttemptID), BaseCommit: baseCommit, StartedAt: time.Now().UTC()}
	if err := eng.Start(ctx, run.RunID, attempt, harnessGate); err != nil {
		return err
	}

	// harnessGate is never empty: every attempt this harness drives
	// gates once, so Start has exactly one valid outcome (fix round 4
	// pass 2, issue 4).
	return reportSettled(ctx, env, store, run.RunID, core.RunWaitingApproval)
}

// Resume continues a run using only state this package's own adapter
// has persisted, plus the fake GitHub log: see harness.Engine.Resume's
// godoc. It sweeps leftover processes first, then decides whether
// there is anything to resume, and what base commit to reset the
// worktree to, from adapter state (this package's own engine_attempts
// bookkeeping) — never from whether commits.json exists. A crash can
// land after the adapter's own two writes (the Store's attempt intent
// and this package's own attemptRow) are durably committed but before
// the intent-recorded hook that writes commits.json ever runs; treating
// a missing commits.json as "nothing to do" would strand that attempt
// forever, since the old code returned before ever opening the engine
// or calling Recover (cross-review pass 4). When the adapter genuinely
// has no intent for this attempt either, there is nothing of this
// package's own to resume: no base record is written, and Resume does
// not start one — every call this harness ever makes follows a Start
// for the same run+attempt in the same iteration, so by the time Resume
// runs, either the adapter already has an intent, or Recover's own
// scan finds a stray Store intent with no matching bookkeeping row
// (fix round 4, issue 1) and marks it needs_reconcile; there is no
// third case where Resume itself needs to invent a fresh attempt.
func (s *shimEngine) Resume(ctx context.Context, env *harness.Env, run harness.RunSpec) error {
	// harness.KillLeftoverProcesses's one specific agent-role EPERM shape
	// is already decomposed by spike/harness/run.go's classifyCleanupEPerm
	// into a more detailed diagnostic (role, pgid, errno=EPERM) than a
	// stage tag could add, so harness.TagCleanupFailure leaves that one
	// shape untouched. Every other failure it can return -- a deadline, an
	// identity mismatch, an unreadable procs/child record, or a
	// stopRecordedChild inconsistency -- previously fell through
	// untagged to classifyChildStderr's generic "action failed" fallback,
	// indistinguishable from every other kind of Resume failure (Factory
	// #100's K2 cleanup classification gap); TagCleanupFailure now tags
	// those with harness.CleanupFailureClass's own bounded class instead.
	if err := harness.KillLeftoverProcesses(harness.ProcsPath(env.Home), 5*time.Second); err != nil {
		return harness.TagCleanupFailure(err)
	}

	eng, store, err := openShim(ctx, env, run)
	if err != nil {
		return k2TagResumeStage("open", err)
	}
	defer func() { _ = eng.Close() }()

	adapterBase, adapterErr := engine.BaseCommitForAttemptForTest(ctx, eng, run.AttemptID)
	switch {
	case adapterErr == nil:
		result := ""
		if _, loadedResult, loadErr := harness.LoadCommits(env.Home); loadErr == nil {
			result = loadedResult
		} else if !os.IsNotExist(loadErr) {
			return k2TagResumeStage("read-attempt", loadErr)
		}
		target := adapterBase
		if result != "" {
			target = result
		}
		if err := shimResetWorktreeTo(env.WorktreeDir, env.Home, target); err != nil {
			return k2TagResumeStage("reset", err)
		}
		// (Re)write commits.json from the adapter's own record, not
		// from whatever it already said: it may be stale, or (this
		// gap) simply missing, so the harness's own I2 check must
		// always compare the worktree against what the adapter
		// actually persisted.
		if err := harness.RecordCommits(env.Home, adapterBase, result); err != nil {
			return k2TagResumeStage("commit-record", err)
		}
	case errors.Is(adapterErr, sql.ErrNoRows):
		// Nothing persisted for this attempt: no base record to write.
		// Recover below either finds nothing to do, or marks
		// needs_reconcile for a stray Store intent with no matching
		// bookkeeping row (fix round 4, issue 1) — neither has a base
		// commit this package can derive.
	default:
		return k2TagResumeStage("read-attempt", adapterErr)
	}

	if err := eng.Recover(ctx); err != nil {
		return k2TagResumeStage("recover", err)
	}

	// Resuming has exactly one valid outcome for every kill point except
	// an approval already reserved before the kill (run.Step == "K6" in
	// spike/harness/run.go's own matrix): there, the recorded decision
	// itself (not merely "was it K6") says whether to expect
	// RunSucceeded or RunFailed, since Approve's own kill point only
	// ever fires after Send has already reserved (and attempted to
	// deliver) it (fix round 4 pass 2, issue 4). A kill during Cancel
	// (K7) never reaches eng.Cancel's own state write at all — Cancel
	// announces K7 before calling it — so resuming afterward still
	// wants RunWaitingApproval, same as every other kill point.
	want := core.RunWaitingApproval
	if run.Step == "K6" {
		_, approved, decided, err := engine.DecidedDecisionForTest(ctx, eng, run.AttemptID)
		if err != nil {
			return k2TagResumeStage("read-attempt", err)
		}
		if decided {
			want = core.RunSucceeded
			if !approved {
				want = core.RunFailed
			}
		}
	}

	if err := reportSettled(ctx, env, store, run.RunID, want); err != nil {
		return k2TagResumeStage("settle", err)
	}
	return nil
}

// k2ResumeStageClass reduces err to a small, fixed error-class label for
// k2TagResumeStage below — never err's own text, which the real
// dependencies a shimEngine.Resume stage can fail against (sqlite driver,
// git, the filesystem) may carry as a path or other attempt-specific
// content. Restricted to the classes spike/harness/run.go's own
// classifyChildStderr is prepared to decode back out of a captured child's
// stderr for the K2 failure evidence runOneAttempt reports (Factory #100);
// anything this switch does not recognize still gets tagged with its stage,
// just with the generic "error" class instead of a more specific one.
func k2ResumeStageClass(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline"
	case errors.Is(err, syscall.EPERM):
		return "EPERM"
	case errors.Is(err, syscall.ESRCH):
		return "ESRCH"
	case errors.Is(err, sql.ErrNoRows):
		return "no-rows"
	case errors.Is(err, os.ErrNotExist):
		return "not-exist"
	default:
		return "error"
	}
}

// k2TagResumeStage returns err annotated with stage — one of this Resume
// call's own fixed, hardcoded steps ("open", "read-attempt", "reset",
// "commit-record", "recover", "settle"; the leading leftover-cleanup sweep
// is never one of these steps — it is tagged separately, by
// harness.TagCleanupFailure at its own call site above, into its own
// "cleanup-stage=<class>" shape rather than one of this function's) — and
// k2ResumeStageClass's bounded error class, as a fixed-shape prefix
// spike/harness/run.go's own classifyChildStderr recognizes and decomposes
// into K2 failure evidence (Factory #100) without ever relaying err's own
// text any further than this child's own stderr, exactly as every other
// diagnostic that package's classifyChildStderr already handles. err is
// still wrapped (%w), so any caller that inspects the returned error with
// errors.Is/As continues to see the original cause.
func k2TagResumeStage(stage string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("k2-resume-stage=%s class=%s: %w", stage, k2ResumeStageClass(err), err)
}

// Approve delivers one approval decision: see harness.Engine.Approve's
// godoc. Send (this package's own) atomically reserves the decision
// before it ever attempts to deliver it, so by the time this returns
// the decision is recorded regardless of whether the workflow itself
// ever runs again in this process — it does not here: the process that
// was blocked in Recv already exited once Start returned, so nothing
// actually resumes the workflow until the Resume call that always
// follows an approve/cancel in spike/harness's own matrix (run.go's
// runOneAttempt) drives it the rest of the way via Engine.Recover.
// Approve itself only has to persist, count once, and announce K6 — and
// the "counted" record it writes is read back from what the adapter
// actually persisted (DecidedDecisionForTest), never from this call's
// own decision parameter, so a bug that let Send apply something other
// than what was asked would show up here instead of being masked (fix
// round 4, issue 4).
func (s *shimEngine) Approve(ctx context.Context, env *harness.Env, decision harness.ApprovalDecision) error {
	eng, _, err := openShim(ctx, env, harness.RunSpec{AttemptID: decision.Attempt})
	if err != nil {
		return err
	}
	defer func() { _ = eng.Close() }()

	runID, err := engine.RunIDForAttemptForTest(ctx, eng, decision.Attempt)
	if err != nil {
		return err
	}
	if err := eng.Send(ctx, runID, decision.Gate, decision.Attempt, decision.Approver, decision.Approved); err != nil {
		return err
	}

	approver, approved, decided, err := engine.DecidedDecisionForTest(ctx, eng, decision.Attempt)
	if err != nil {
		return err
	}
	if !decided {
		return fmt.Errorf("harness shim: attempt %s has no reserved decision after a successful Send", decision.Attempt)
	}
	persisted := harness.ApprovalDecision{Gate: decision.Gate, Attempt: decision.Attempt, Approver: approver, Approved: approved}

	counted, err := harness.ApprovalCounted(env.Home, persisted.Gate, persisted.Attempt, persisted.Approver)
	if err != nil {
		return err
	}
	if !counted {
		if err := harness.RecordApprovalCounted(env.Home, persisted); err != nil {
			return err
		}
	}
	return env.Announce(harness.KillPoint("K6"))
}

// Cancel stops an in-progress run: see harness.Engine.Cancel's godoc. A
// run already terminal is a no-op returning nil, without announcing K7
// at all — nothing is "in progress" to announce. After eng.Cancel
// returns, this reads the run's own state back from core.Store and
// requires it to be exactly RunCancelled, not merely some terminal
// state — this package's Cancel is documented to record the run
// cancelled before returning, so a bug that left it anywhere else
// (including a different terminal state) would fail the matrix here
// instead of only showing up as a stray process later (fix round 4,
// issue 4; tightened to the exact state in fix round 4 pass 2, issue
// 4).
func (s *shimEngine) Cancel(ctx context.Context, env *harness.Env, run harness.RunSpec) error {
	eng, store, err := openShim(ctx, env, run)
	if err != nil {
		return err
	}
	defer func() { _ = eng.Close() }()

	curr, err := shimGetRun(ctx, store, run.RunID)
	if err != nil {
		return err
	}
	if curr.State.IsTerminal() {
		return nil
	}

	if err := env.Announce(harness.KillPoint("K7")); err != nil {
		return err
	}

	if err := eng.Cancel(ctx, run.RunID, core.Attempt{ID: core.AttemptID(run.AttemptID)}, curr.Version); err != nil {
		return err
	}

	after, err := shimGetRun(ctx, store, run.RunID)
	if err != nil {
		return err
	}
	if after.State != core.RunCancelled {
		return fmt.Errorf("harness shim: run %s state = %q after Cancel, want %q", run.RunID, after.State, core.RunCancelled)
	}

	return harness.KillLeftoverProcesses(harness.ProcsPath(env.Home), 5*time.Second)
}

// shimExecutor implements core.Executor for the harness shim: this
// package's Engine wires its one StepRunAgent step through exactly one
// core.Executor.Run call per attempt, so everything harness.Engine.Start's
// godoc asks for between K2 and K4 — spawning the agent, editing and
// committing the worktree, posting the result comment — runs inside this
// one call. It operates on exactly input.WorkDir, the one directory the
// adapter told it to use (fix round 4, issue 4) — openShim's
// SetWorkDirForTest override makes that literally equal env.WorktreeDir,
// the fixed path spike/harness's own orchestrator inspects for CheckI2,
// so the two are no longer two separate directories the adapter never
// connects.
type shimExecutor struct {
	env *harness.Env
	run harness.RunSpec
}

func (s *shimExecutor) Run(_ context.Context, input core.StepInput) (core.StepResult, error) {
	if err := shimRunAgent(s.env, input.WorkDir); err != nil {
		return core.StepResult{}, err
	}
	if err := s.env.Announce(harness.KillPoint("K3")); err != nil {
		return core.StepResult{}, err
	}
	// The result commit recorded for I2 is read back fresh from
	// input.WorkDir's own current git HEAD, not from shimCommitWorktree's
	// in-memory return value threaded through shimRunAgent (fix round 4
	// pass 2, issue 4): core.Attempt and core.CheckAttempt carry no
	// commit field at all for this to come from instead (internal/core
	// is out of scope to extend), and this has to happen synchronously
	// here, before Run returns, or a kill right after K3 would leave the
	// worktree already at the result commit with commits.json never
	// updated to match it -- a false CheckI2 failure. The closest
	// available "state the adapter persisted" is therefore the actual,
	// current on-disk state of core.StepInput.WorkDir, the one directory
	// the adapter (via SetWorkDirForTest) told this executor to use,
	// read independently of any value an earlier call already computed.
	resultCommit, err := shimRunGit(input.WorkDir, "rev-parse", "HEAD")
	if err != nil {
		return core.StepResult{}, err
	}
	base, _, err := harness.LoadCommits(s.env.Home)
	if err != nil {
		return core.StepResult{}, err
	}
	// Executor-owned evidence (design.md "Orchestrator correction 3"):
	// the result commit is the executor's own effect, so this is the
	// only place that ever writes it.
	if err := harness.RecordCommits(s.env.Home, base, resultCommit); err != nil {
		return core.StepResult{}, err
	}
	if err := shimPostResultComment(s.env, s.run); err != nil {
		return core.StepResult{}, err
	}
	return core.StepResult{Status: core.StepSucceeded}, nil
}

// harnessAgentChildSleep is deliberately very long: the agent's own
// child must still be running whenever a kill point checks whether it
// is alive (I5), with no dependency on racing a short natural timeout.
const harnessAgentChildSleep = "24h"

func shimStartAgent(env *harness.Env, workDir string) (*exec.Cmd, *bufio.Scanner, error) {
	args := []string{"-worktree=" + workDir,
		"-sleep=1ms",
		"-child-sleep=" + harnessAgentChildSleep,
		"-child-exit=0",
		"-child-record-dir=" + env.Home,
	}
	if role := os.Getenv("ONRISE_K2_AGENT_EDIT_ROLE"); role == "original" || role == "replay" {
		args = append(args, "-edit-role="+role)
	}
	cmd := exec.Command(env.AgentBinary, args...) //nolint:gosec // env.AgentBinary is the harness-built fakeagent binary path, never external input
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}
	return cmd, bufio.NewScanner(stdout), nil
}

// shimAwaitAction scans the agent's JSONL stdout for the next line
// naming action want, ignoring any other action in between.
func shimAwaitAction(scanner *bufio.Scanner, want string) error {
	for scanner.Scan() {
		var action struct {
			Action string `json:"action"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &action); err != nil {
			continue
		}
		if action.Action == want {
			return nil
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	return io.ErrUnexpectedEOF
}

func shimDrainAndReap(cmd *exec.Cmd, scanner *bufio.Scanner) {
	for scanner.Scan() { //nolint:revive // draining stdout before reaping; nothing to do with each line
	}
	_ = cmd.Wait()
}

// shimRunAgent is the entire fakeagent spawn/track/await/kill sequence
// for one attempt: spawn it, persist its PID to procs.json (I5) before
// announcing K2, wait for its edit and commit it, wait for it to
// report spawning its own child, then stop its whole process group.
// workDir is the adapter's own core.StepInput.WorkDir (fix round 4,
// issue 4) — SetWorkDirForTest makes it equal env.WorktreeDir, but this
// never reaches past input to env.WorktreeDir directly.
//
// shimRunAgent runs as part of shimExecutor.Run, this harness's
// core.Executor: per core.Executor's own contract, the executor owns
// its process tree, so the PID write just below is this package's one
// and only place that writes a process record, and it is the
// executor's own responsibility to write it, not the harness
// orchestrating around it (fix round 4 pass 2, issue 4).
func shimRunAgent(env *harness.Env, workDir string) (err error) {
	return shimRunAgentWithStart(env, workDir, shimStartAgent, procs.DefaultLookup)
}

func shimRunAgentWithStart(env *harness.Env, workDir string, start func(*harness.Env, string) (*exec.Cmd, *bufio.Scanner, error), lookup func(int) (procs.Identity, error)) (err error) {
	cmd, scanner, err := start(env, workDir)
	if err != nil {
		return err
	}
	tracked := false
	defer func() {
		if !tracked {
			cleanupErr := harness.KillProcessGroupUntilDead(cmd.Process.Pid, 5*time.Second)
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			err = errors.Join(err, cleanupErr)
		}
	}()
	existing, err := shimReadProcs(env.Home)
	if err != nil {
		return err
	}
	id, err := lookup(cmd.Process.Pid)
	if err != nil {
		return fmt.Errorf("reading identity of just-started agent pid %d: %w", cmd.Process.Pid, err)
	}
	if id.StartTime <= 0 || id.GroupID != cmd.Process.Pid {
		return fmt.Errorf("invalid identity of just-started agent pid %d", cmd.Process.Pid)
	}
	// Executor-owned evidence (design.md "Orchestrator correction 3"):
	// the process the executor started, written only here.
	entry := shimProcEntry{PID: cmd.Process.Pid, Role: "agent", StartTime: id.StartTime}
	if err := shimWriteProcs(env.Home, append(existing, entry)); err != nil {
		return err
	}
	tracked = true
	if err := env.Announce(harness.KillPoint("K2")); err != nil {
		return err
	}

	if err := shimAwaitAction(scanner, "edit_file"); err != nil {
		return fmt.Errorf("awaiting edit_file: %w", err)
	}
	if _, err := shimCommitWorktree(workDir, "result"); err != nil {
		return err
	}

	if err := shimAwaitAction(scanner, "spawn_child"); err != nil {
		return fmt.Errorf("awaiting spawn_child: %w", err)
	}

	if err := harness.KillProcessGroupUntilDead(cmd.Process.Pid, 5*time.Second); err != nil {
		if cleanupErr := harness.KillLeftoverProcesses(harness.ProcsPath(env.Home), 5*time.Second); cleanupErr != nil {
			return errors.Join(err, cleanupErr)
		}
	}
	shimDrainAndReap(cmd, scanner)
	return nil
}

type shimCommentDTO struct {
	ID   string `json:"id"`
	Body string `json:"body"`
}

func shimPostComment(addr, id, body string) error {
	b, err := json.Marshal(shimCommentDTO{ID: id, Body: body})
	if err != nil {
		return err
	}
	resp, err := http.Post(addr+"/comments", "application/json", bytes.NewReader(b)) //nolint:gosec // addr is the harness-controlled fake GitHub address, never external input
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("POST %s/comments: status %d", addr, resp.StatusCode)
	}
	return nil
}

func shimCommentAlreadyPosted(addr, marker string) (bool, error) {
	resp, err := http.Get(addr + "/comments") //nolint:gosec // addr is the harness-controlled fake GitHub address, never external input
	if err != nil {
		return false, err
	}
	defer func() { _ = resp.Body.Close() }()
	var comments []shimCommentDTO
	if err := json.NewDecoder(resp.Body).Decode(&comments); err != nil {
		return false, err
	}
	for _, c := range comments {
		if harness.ExtractMarker(c.Body) == marker {
			return true, nil
		}
	}
	return false, nil
}

// shimPostResultComment posts run's result comment, checking the fake
// GitHub log for the hidden marker first so a replay of this same step
// (this package's StepRunAgent step re-executing from scratch because
// its own DBOS checkpoint never landed before a kill) never double-posts
// it (I1) — mirroring spike/dbos's own postCommentStep. env.Announce(K4)
// fires right after the POST is confirmed accepted, a fact already true
// on the fake GitHub server regardless of whether this step's own
// checkpoint has landed yet.
func shimPostResultComment(env *harness.Env, run harness.RunSpec) error {
	marker := run.RunID + "/" + run.Step + "/" + run.AttemptID
	already, err := shimCommentAlreadyPosted(env.GitHubAddr, marker)
	if err != nil {
		return err
	}
	if !already {
		body := fmt.Sprintf("result for %s <!-- onrise:%s -->", run.AttemptID, marker)
		if err := shimPostComment(env.GitHubAddr, run.AttemptID, body); err != nil {
			return err
		}
	}
	return env.Announce(harness.KillPoint("K4"))
}

type shimProcEntry struct {
	PID       int    `json:"pid"`
	Role      string `json:"role"`
	StartTime int64  `json:"start_time,omitempty"`
}

func shimReadProcs(home string) ([]shimProcEntry, error) {
	data, err := os.ReadFile(harness.ProcsPath(home)) //nolint:gosec // home is a harness-controlled ONRISE_HOME-shaped directory, never external input
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var entries []shimProcEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		return nil, err
	}
	return entries, nil
}

func shimWriteProcs(home string, entries []shimProcEntry) error {
	b, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	return os.WriteFile(harness.ProcsPath(home), b, 0o600) //nolint:gosec // home is a harness-controlled ONRISE_HOME-shaped directory, never external input
}

// shimRunGit is a line-for-line adaptation of spike/dbos/worktree.go's
// own runGit: spike/ is never importable from internal/engine (AC8), so
// this package's own small git-worktree helpers for the harness shim
// are duplicated here rather than shared.
func shimRunGit(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...) //nolint:gosec // dir is a harness-controlled worktree path, never external input
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=onrise-harness-shim", "GIT_AUTHOR_EMAIL=onrise-harness-shim@example.invalid",
		"GIT_COMMITTER_NAME=onrise-harness-shim", "GIT_COMMITTER_EMAIL=onrise-harness-shim@example.invalid",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %v: %w: %s", args, err, out)
	}
	return strings.TrimSpace(string(out)), nil
}

func shimInitWorktreeRepo(dir string) (string, error) {
	if _, err := shimRunGit(dir, "init", "-q"); err != nil {
		return "", err
	}
	if _, err := shimRunGit(dir, "commit", "-q", "--allow-empty", "-m", "base"); err != nil {
		return "", err
	}
	return shimRunGit(dir, "rev-parse", "HEAD")
}

func shimCommitWorktree(dir, msg string) (string, error) {
	if _, err := shimRunGit(dir, "add", "-A"); err != nil {
		return "", err
	}
	if _, err := shimRunGit(dir, "commit", "-q", "--allow-empty", "-m", msg); err != nil {
		return "", err
	}
	return shimRunGit(dir, "rev-parse", "HEAD")
}

// shimConfineToHome refuses unless dir -- resolved through any symlinks
// -- sits strictly inside home and is itself a git worktree's toplevel,
// the same safety check spike/dbos/worktree.go's own confineToHome uses
// before running destructive git commands.
func shimConfineToHome(dir, home string) error {
	resolvedDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return fmt.Errorf("resolving worktree path %s: %w", dir, err)
	}
	resolvedHome, err := filepath.EvalSymlinks(home)
	if err != nil {
		return fmt.Errorf("resolving home path %s: %w", home, err)
	}
	rel, err := filepath.Rel(resolvedHome, resolvedDir)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("refusing to reset worktree %s: not strictly inside home %s", dir, home)
	}
	toplevel, err := shimRunGit(resolvedDir, "rev-parse", "--show-toplevel")
	if err != nil {
		return fmt.Errorf("resolving git toplevel of %s: %w", dir, err)
	}
	resolvedToplevel, err := filepath.EvalSymlinks(toplevel)
	if err != nil {
		return fmt.Errorf("resolving git toplevel path %s: %w", toplevel, err)
	}
	if resolvedToplevel != resolvedDir {
		return fmt.Errorf("refusing to reset worktree %s: git toplevel %s is not the worktree itself", dir, resolvedToplevel)
	}
	return nil
}

// shimResetWorktreeTo discards anything uncommitted and anything
// committed past commit, returning dir to exactly that commit (rule 3
// of docs/MVP/tasks.md "Reconciling external effects").
func shimResetWorktreeTo(dir, home, commit string) error {
	if err := shimConfineToHome(dir, home); err != nil {
		return err
	}
	if _, err := shimRunGit(dir, "reset", "--hard", commit); err != nil {
		return err
	}
	_, err := shimRunGit(dir, "clean", "-fd")
	return err
}
