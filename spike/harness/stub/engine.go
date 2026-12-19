package stub

import (
	"context"
	"fmt"

	"github.com/onrise-factory/runtime/spike/harness"
)

func init() {
	harness.Register("stub", func() harness.Engine {
		return &engine{checkMarkerBeforePosting: true, checkApprovalBeforeCounting: true, cleanupOnCancel: true}
	})
	harness.Register("stub-missing-marker", func() harness.Engine {
		return &engine{checkMarkerBeforePosting: false, checkApprovalBeforeCounting: true, cleanupOnCancel: true}
	})
	harness.Register("stub-double-approval", func() harness.Engine {
		return &engine{checkMarkerBeforePosting: true, checkApprovalBeforeCounting: false, cleanupOnCancel: true}
	})
	harness.Register("stub-leaked-child", func() harness.Engine {
		return &engine{checkMarkerBeforePosting: true, checkApprovalBeforeCounting: true, cleanupOnCancel: false}
	})
}

// engine is the one Engine type every stub name registers, differing only
// in which of three known behaviors it gets right:
//
//   - checkMarkerBeforePosting: "stub" (true) checks the marker before
//     posting a comment, so it never posts the same result twice;
//     "stub-missing-marker" (false) always posts, intended to fail I1.
//   - checkApprovalBeforeCounting: "stub" (true) checks whether a decision
//     was already counted before counting it; "stub-double-approval"
//     (false) always counts, intended to fail I3.
//   - cleanupOnCancel: "stub" (true) stops every process it started when
//     cancelled; "stub-leaked-child" (false) does not, intended to fail
//     I5.
type engine struct {
	checkMarkerBeforePosting    bool
	checkApprovalBeforeCounting bool
	cleanupOnCancel             bool
}

// Start records intent (K1), runs the agent against a real git worktree —
// committing the agent's edit at the point the worktree actually changed
// (K3) — and then posts the result comment, deferring to postComment for
// the marker-check behavior that distinguishes "stub" from
// "stub-missing-marker".
func (e *engine) Start(_ context.Context, env *harness.Env, run harness.RunSpec) error {
	if err := recordIntent(env, run); err != nil {
		return err
	}
	if err := announce(env, "K1"); err != nil {
		return err
	}

	baseCommit, err := initWorktreeRepo(env.WorktreeDir)
	if err != nil {
		return err
	}
	resultCommit := baseCommit

	if env.AgentBinary != "" {
		resultCommit, err = e.runAgent(env, baseCommit)
		if err != nil {
			return err
		}
	} else {
		if err := announce(env, "K2"); err != nil {
			return err
		}
		if err := announce(env, "K3"); err != nil {
			return err
		}
	}

	if err := recordCommits(env, commitPair{Base: baseCommit, Result: resultCommit}); err != nil {
		return err
	}

	return e.postComment(env, run)
}

// runAgent starts the fakeagent child, announcing K2 as soon as it is
// running (not after it has made any progress), commits its edit and
// announces K3 the moment that commit lands, then records the agent's and
// its child's PIDs under Env.Home (procs.json) so a later Resume or Cancel
// — even in a brand new process with no live handle — can find and kill
// them (see cleanupLeftoverProcesses).
func (e *engine) runAgent(env *harness.Env, baseCommit string) (resultCommit string, err error) {
	cmd, scanner, err := startAgent(env)
	if err != nil {
		return "", err
	}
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
	if err := announce(env, "K3"); err != nil {
		return "", err
	}

	childPID, err := awaitAction(scanner, "spawn_child")
	if err != nil {
		return "", fmt.Errorf("awaiting spawn_child: %w", err)
	}
	if err := writeProcs(env, []procEntry{
		{PID: cmd.Process.Pid, Role: "agent"},
		{PID: childPID, Role: "agent-child"},
	}); err != nil {
		return "", err
	}

	go drainAndReap(cmd, scanner)
	return resultCommit, nil
}

// postComment posts the result comment for run, embedding its marker in
// the body (I1), skipping the post only when checkMarkerBeforePosting is
// set and the marker is already present.
func (e *engine) postComment(env *harness.Env, run harness.RunSpec) error {
	m := marker(run)
	if e.checkMarkerBeforePosting {
		posted, err := markerAlreadyPostedHTTP(env.GitHubAddr, m)
		if err != nil {
			return err
		}
		if posted {
			return e.announceAfterPost(env)
		}
	}
	body := fmt.Sprintf("result for %s <!-- marker:%s -->", run.AttemptID, m)
	if err := postCommentHTTP(env.GitHubAddr, run.AttemptID, body); err != nil {
		return err
	}
	return e.announceAfterPost(env)
}

func (e *engine) announceAfterPost(env *harness.Env) error {
	if err := announce(env, "K4"); err != nil {
		return err
	}
	if err := announce(env, "K5"); err != nil {
		return err
	}
	return status(env, "waiting_approval")
}

// Resume re-does the idempotent parts of a run that a restart may have
// interrupted mid-way: posting the result comment if it never landed,
// cleaning up any process left running by a kill between K2 and K3/K5
// (regardless of which gate the run was at), and applying any approval
// decision that was persisted but never counted.
func (e *engine) Resume(_ context.Context, env *harness.Env, run harness.RunSpec) error {
	if err := e.postComment(env, run); err != nil {
		return err
	}
	if err := cleanupLeftoverProcesses(env); err != nil {
		return err
	}
	return e.applyApproval(env)
}

// applyApproval counts the persisted decision, if any, deferring to
// checkApprovalBeforeCounting for the double-counting behavior that
// distinguishes "stub" from "stub-double-approval".
func (e *engine) applyApproval(env *harness.Env) error {
	decision, ok, err := loadDecision(env)
	if err != nil || !ok {
		return err
	}
	if e.checkApprovalBeforeCounting {
		counted, err := isApprovalCounted(env, decision)
		if err != nil {
			return err
		}
		if counted {
			return nil
		}
	}
	return appendCountedApproval(env, decision)
}

// Approve only persists the decision and announces K6 (after it is
// stored, before the run resumes, per docs/MVP/tasks.md); counting is
// deferred entirely to the next Resume, which is what lets a kill exactly
// at K6 be simulated by stopping here and calling Resume separately.
func (e *engine) Approve(_ context.Context, env *harness.Env, decision harness.ApprovalDecision) error {
	if err := persistDecision(env, decision); err != nil {
		return err
	}
	return announce(env, "K6")
}

// Cancel announces K7 first (cancellation is in progress, not finished —
// per docs/MVP/tasks.md), then stops every process the run started unless
// cleanupOnCancel is false, the behavior that distinguishes "stub" from
// "stub-leaked-child".
func (e *engine) Cancel(_ context.Context, env *harness.Env, _ harness.RunSpec) error {
	if err := announce(env, "K7"); err != nil {
		return err
	}
	if !e.cleanupOnCancel {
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
