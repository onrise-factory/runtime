package stub

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/onrise-factory/runtime/internal/procs"
	"github.com/onrise-factory/runtime/spike/harness"
)

func init() {
	harness.Register("stub", func() harness.Engine {
		return &engine{checkMarkerBeforePosting: true, checkApprovalBeforeCounting: true, cleanupLeftovers: true}
	})
	harness.Register("stub-missing-marker", func() harness.Engine {
		return &engine{checkMarkerBeforePosting: false, checkApprovalBeforeCounting: true, cleanupLeftovers: true}
	})
	harness.Register("stub-double-approval", func() harness.Engine {
		return &engine{checkMarkerBeforePosting: true, checkApprovalBeforeCounting: false, cleanupLeftovers: true}
	})
	harness.Register("stub-leaked-child", func() harness.Engine {
		return &engine{checkMarkerBeforePosting: true, checkApprovalBeforeCounting: true, cleanupLeftovers: false}
	})
}

// engine is the one Engine type every stub name registers, differing only
// in which of three known behaviors it gets right:
//
//   - checkMarkerBeforePosting: "stub" (true) checks GitHub for the
//     marker before posting a comment it has no local record of having
//     posted; "stub-missing-marker" (false) always posts in that case,
//     intended to fail I1 -- but only at K4, the one window where the
//     comment is already on GitHub but the local "posted" record isn't
//     written yet (see postComment).
//   - checkApprovalBeforeCounting: "stub" (true) checks whether a decision
//     was already counted before counting it; "stub-double-approval"
//     (false) always counts, intended to fail I3.
//   - cleanupLeftovers: "stub" (true) stops any process left running by
//     an earlier, interrupted attempt, on Resume and on Cancel;
//     "stub-leaked-child" (false) does not, intended to fail I5. This
//     only matters between K2 (the agent just started) and the point its
//     edit is captured, where the agent's group is stopped unconditionally
//     as ordinary lifecycle cleanup, not as this fallback.
type engine struct {
	checkMarkerBeforePosting    bool
	checkApprovalBeforeCounting bool
	cleanupLeftovers            bool
}

// Start records the worktree's base commit before K1 (docs/MVP/tasks.md
// "Reconciling external effects" rule 1), runs the agent and captures its
// edit, then posts the result comment, deferring to postComment for the
// marker-check behavior that distinguishes "stub" from
// "stub-missing-marker".
func (e *engine) Start(_ context.Context, env *harness.Env, run harness.RunSpec) error {
	baseCommit, err := initWorktreeRepo(env.WorktreeDir)
	if err != nil {
		return err
	}
	if err := recordIntent(env, run); err != nil {
		return err
	}
	if err := recordCommits(env, baseCommit, ""); err != nil {
		return err
	}
	if err := announce(env, "K1"); err != nil {
		return err
	}

	if err := e.ensureResult(env, baseCommit); err != nil {
		return err
	}

	return e.postComment(env, run)
}

// ensureResult makes sure commits.json has a non-empty result commit for
// this attempt, running the agent (if one is configured) when it does
// not. Start and Resume both call this through the same path: if a crash
// landed after the worktree was reset to its base commit (reconcileWorktree)
// but before a result was ever recorded, the only safe continuation is to
// redo the work from that clean base -- never to act as though a result
// already existed (docs/MVP/tasks.md "Reconciling external effects" rule
// 3). This is deliberately simpler than marking the run needs_reconcile:
// postComment and applyApproval both run only after this succeeds, so an
// attempt with no recorded result cannot have had anything external (a
// comment, a counted approval) happen yet, and redoing the agent step has
// nothing to reconcile against.
func (e *engine) ensureResult(env *harness.Env, baseCommit string) error {
	_, result, err := LoadCommits(env)
	if err != nil {
		return err
	}
	if result != "" {
		return nil
	}
	if env.AgentBinary == "" {
		return recordCommits(env, baseCommit, baseCommit)
	}
	_, err = e.runAgent(env, baseCommit)
	return err
}

// runAgent starts the fakeagent child, persisting its PID before
// announcing K2 (so a kill right at that announcement still leaves
// something for a later cleanup to find -- merged with whatever
// procs.json already recorded, so a redo through ensureResult never loses
// the record of an earlier, still-possibly-alive attempt's process), waits
// for its edit and commits it, then stops the agent's whole process group
// -- its job is done, and this is ordinary lifecycle cleanup, not the
// cleanupLeftovers fallback -- before announcing K3 and recording the
// result commit.
func (e *engine) runAgent(env *harness.Env, baseCommit string) (resultCommit string, err error) {
	return e.runAgentWithStart(env, baseCommit, startAgent, procs.DefaultLookup)
}

func (e *engine) runAgentWithStart(env *harness.Env, baseCommit string, start agentStarter, lookup func(int) (procs.Identity, error)) (resultCommit string, err error) {
	cmd, scanner, err := start(env)
	if err != nil {
		return "", err
	}
	tracked := false
	defer func() {
		if !tracked {
			cleanupErr := killGroupUntilDead(cmd.Process.Pid, 5*time.Second)
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			err = errors.Join(err, cleanupErr)
		}
	}()
	existing, err := readProcs(env)
	if err != nil {
		return "", err
	}
	id, err := lookup(cmd.Process.Pid)
	if err != nil {
		return "", fmt.Errorf("reading identity of just-started agent pid %d: %w", cmd.Process.Pid, err)
	}
	if id.StartTime <= 0 || id.GroupID != cmd.Process.Pid {
		return "", fmt.Errorf("invalid identity of just-started agent pid %d", cmd.Process.Pid)
	}
	entry := procEntry{PID: cmd.Process.Pid, Role: "agent", StartTime: id.StartTime}
	if err := writeProcs(env, append(existing, entry)); err != nil {
		return "", err
	}
	tracked = true
	if err := announce(env, "K2"); err != nil {
		return "", err
	}

	if _, err := awaitAction(scanner, "edit_file"); err != nil {
		return "", fmt.Errorf("awaiting edit_file: %w", err)
	}
	resultCommit, err = commitWorktree(env.WorktreeDir, "result")
	if err != nil {
		return "", err
	}

	if _, err := awaitAction(scanner, "spawn_child"); err != nil {
		return "", fmt.Errorf("awaiting spawn_child: %w", err)
	}

	// killGroupUntilDead both sends the kill and confirms the whole group
	// -- the leader and the child it spawned, a separate process in the
	// same group, reaped by the kernel's own subreaper rather than by
	// this process (its grandparent, not its parent) -- is fully gone,
	// re-sending SIGKILL on every poll tick rather than trusting one
	// signal to reach a process a busy machine is slow to schedule or
	// exit. This is ordinary lifecycle cleanup, not the cleanupLeftovers
	// fallback, and running it before drainAndReap (rather than after,
	// as a separate confirmation step) just means the leader may still be
	// a zombie when it returns success; ProcessGroupAlive already treats
	// a zombie as not alive, and drainAndReap below still reaps it.
	if err := killGroupUntilDead(cmd.Process.Pid, 5*time.Second); err != nil {
		if cleanupErr := cleanupLeftoverProcesses(env); cleanupErr != nil {
			return "", errors.Join(err, cleanupErr)
		}
	}
	// Synchronous, not backgrounded: CheckI5 must never race a reap this
	// call started but did not wait for. The kill already made the
	// agent's stdout pipe close and the process itself exit, so this
	// returns quickly, not after any real wait.
	drainAndReap(cmd, scanner)

	if err := announce(env, "K3"); err != nil {
		return "", err
	}
	if err := recordCommits(env, baseCommit, resultCommit); err != nil {
		return "", err
	}
	return resultCommit, nil
}

// postComment posts the result comment for run exactly once, ever. If
// this attempt already has a local record of having posted (isPosted), it
// does nothing further: that record is written right after announcing
// K4, so its absence means either nothing has been posted yet, or GitHub
// accepted the post but a kill landed before the runtime recorded it --
// the one window ("at K4") where checkMarkerBeforePosting's GitHub lookup
// is what tells "stub" apart from "stub-missing-marker".
func (e *engine) postComment(env *harness.Env, run harness.RunSpec) error {
	posted, err := isPosted(env)
	if err != nil {
		return err
	}
	if !posted {
		m := marker(run)
		alreadyOnGitHub := false
		if e.checkMarkerBeforePosting {
			alreadyOnGitHub, err = markerAlreadyPostedHTTP(env.GitHubAddr, m)
			if err != nil {
				return err
			}
		}
		if !alreadyOnGitHub {
			body := fmt.Sprintf("result for %s <!-- onrise:%s -->", run.AttemptID, m)
			if err := postCommentHTTP(env.GitHubAddr, run.AttemptID, body); err != nil {
				return err
			}
		}
		if err := announce(env, "K4"); err != nil {
			return err
		}
		if err := markPosted(env); err != nil {
			return err
		}
	}
	if err := announce(env, "K5"); err != nil {
		return err
	}
	return status(env, "waiting_approval")
}

// Resume reconciles the worktree and process state an interruption may
// have left behind, then re-does whatever idempotent work Start did not
// finish: redoing the agent step if its result was never recorded,
// posting the result comment if it never durably landed, and applying
// any approval decision that was persisted but never counted. Applying
// the approval does not depend on the worktree having anything recorded
// at all -- an Approve that landed before Start ever ran still counts,
// exactly once, independent of whichever of these other steps had
// something to do.
func (e *engine) Resume(_ context.Context, env *harness.Env, run harness.RunSpec) error {
	if e.cleanupLeftovers {
		if err := cleanupLeftoverProcesses(env); err != nil {
			return err
		}
	}
	base, hasBase, err := e.reconcileWorktree(env)
	if err != nil {
		return err
	}
	if hasBase {
		if err := e.ensureResult(env, base); err != nil {
			return err
		}
		if err := e.postComment(env, run); err != nil {
			return err
		}
	}
	return e.applyApproval(env)
}

// reconcileWorktree returns the worktree to its recorded result commit if
// one was saved, or its recorded base commit otherwise, discarding
// anything else -- docs/MVP/tasks.md "Reconciling external effects" rule
// 3 -- and reports the base commit back to the caller, which needs it to
// redo the agent step (ensureResult) if no result was ever recorded. A
// missing commits.json means Start never got far enough to record even
// the base commit, which can only happen before K1, the very first kill
// point, before Start has done anything else worth reconciling.
func (e *engine) reconcileWorktree(env *harness.Env) (base string, hasBase bool, err error) {
	base, result, err := LoadCommits(env)
	if err != nil {
		if os.IsNotExist(err) {
			return "", false, nil
		}
		return "", false, err
	}
	target := base
	if result != "" {
		target = result
	}
	if err := resetWorktreeTo(env.WorktreeDir, env.Home, target); err != nil {
		return "", false, err
	}
	return base, true, nil
}

// applyApproval counts the persisted decision, if any, deferring to
// checkApprovalBeforeCounting for the double-counting behavior that
// distinguishes "stub" from "stub-double-approval". Both Approve (the
// first time a decision is seen) and Resume (recovering from a kill
// anywhere around K6) call this through the same check, so "stub" never
// double-counts regardless of which one a kill interrupted.
func (e *engine) applyApproval(env *harness.Env) error {
	decision, ok, err := loadDecision(env)
	if err != nil || !ok {
		return err
	}
	if e.checkApprovalBeforeCounting {
		counted, err := harness.ApprovalCounted(env.Home, decision.Gate, decision.Attempt, decision.Approver)
		if err != nil {
			return err
		}
		if counted {
			return nil
		}
	}
	return harness.RecordApprovalCounted(env.Home, decision)
}

// Approve persists the decision and applies it -- counting it exactly
// once, per applyApproval's check -- before announcing K6 (after the
// decision is stored, before the run resumes, per docs/MVP/tasks.md).
// Counting here, rather than deferring it to Resume, is what makes a kill
// exactly at K6 meaningful to simulate: a fresh Engine instance, later
// handed the same decision again through Resume, must see it already
// counted and skip it -- which "stub-double-approval" fails to do.
func (e *engine) Approve(_ context.Context, env *harness.Env, decision harness.ApprovalDecision) error {
	if err := persistDecision(env, decision); err != nil {
		return err
	}
	if err := e.applyApproval(env); err != nil {
		return err
	}
	return announce(env, "K6")
}

// Cancel announces K7 first (cancellation is in progress, not finished --
// per docs/MVP/tasks.md), then falls back to cleanupLeftoverProcesses for
// anything an earlier, interrupted Start left running (the agent's own
// group is ordinarily already stopped by the time Start returns, so this
// usually has nothing to do), unless cleanupLeftovers is false, the
// behavior that distinguishes "stub" from "stub-leaked-child".
func (e *engine) Cancel(_ context.Context, env *harness.Env, _ harness.RunSpec) error {
	if err := announce(env, "K7"); err != nil {
		return err
	}
	if !e.cleanupLeftovers {
		return nil
	}
	return cleanupLeftoverProcesses(env)
}

func announce(env *harness.Env, kp string) error {
	if env.Announce == nil {
		return nil
	}
	return env.Announce(harness.KillPoint(kp))
}

func status(env *harness.Env, s string) error {
	if env.Status == nil {
		return nil
	}
	return env.Status(s)
}
