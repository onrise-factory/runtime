package sqlitesm

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/onrise-factory/runtime/spike/harness"
)

func init() {
	harness.Register("sqlitesm", func() harness.Engine { return &engine{} })
}

// Options configures one engine instance. SkipStep makes ensureResult
// record a result commit equal to the base commit without spawning the
// fakeagent -- a defined outcome for an attempt whose step is skipped,
// rather than a crash. The registered "sqlitesm" engine always uses the
// zero value (every step runs).
type Options struct {
	SkipStep bool
}

// engine is the one harness.Engine type this package registers.
type engine struct {
	Options
}

// Start begins a new run: it records the worktree's base commit and the
// attempt intent in one BEGIN IMMEDIATE transaction before announcing K1
// (AC3's K1 transaction), then ensures a result exists and posts the
// result comment.
func (e *engine) Start(_ context.Context, env *harness.Env, run harness.RunSpec) error {
	baseCommit, err := initWorktreeRepo(env.WorktreeDir)
	if err != nil {
		return err
	}

	db, err := openDB(env.Home)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()

	if err := withImmediateTx(db, func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO attempts(run_id, step, attempt_id, base_commit, status) VALUES (?, ?, ?, ?, 'running')`,
			run.RunID, run.Step, run.AttemptID, baseCommit)
		return err
	}); err != nil {
		return err
	}
	if err := harness.RecordCommits(env.Home, baseCommit, ""); err != nil {
		return err
	}
	if err := announce(env, "K1"); err != nil {
		return err
	}

	if err := e.ensureResult(db, env, run, baseCommit); err != nil {
		return err
	}
	return e.postComment(db, env, run)
}

// ensureResult makes sure the attempt's result_commit is recorded,
// running the agent (or, with Options.SkipStep, skipping it) when it is
// not. Start and Resume both call this through the same path: if a crash
// landed after the worktree was reset to its base commit but before a
// result was ever recorded, the only safe continuation is to redo the
// work from that clean base (docs/MVP/tasks.md "Reconciling external
// effects" rule 3).
func (e *engine) ensureResult(db *sql.DB, env *harness.Env, run harness.RunSpec, baseCommit string) error {
	var result string
	if err := db.QueryRow(`SELECT result_commit FROM attempts WHERE attempt_id = ?`, run.AttemptID).Scan(&result); err != nil {
		return err
	}
	if result != "" {
		return nil
	}

	if e.SkipStep {
		if err := withImmediateTx(db, func(tx *sql.Tx) error {
			_, err := tx.Exec(`UPDATE attempts SET result_commit = ? WHERE attempt_id = ?`, baseCommit, run.AttemptID)
			return err
		}); err != nil {
			return err
		}
		return harness.RecordCommits(env.Home, baseCommit, baseCommit)
	}

	resultCommit, err := runAgent(env)
	if err != nil {
		return err
	}
	if err := withImmediateTx(db, func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE attempts SET result_commit = ? WHERE attempt_id = ?`, resultCommit, run.AttemptID)
		return err
	}); err != nil {
		return err
	}
	return harness.RecordCommits(env.Home, baseCommit, resultCommit)
}

// postComment posts the result comment for run exactly once, ever,
// checking GitHub for the marker before posting if this attempt has no
// local record of having posted yet (the one window -- at K4 -- where the
// comment can already be on GitHub but not yet durably recorded locally).
// It never moves the attempt backward: once a decision has reached it
// ('approved' or 'completed'), it still posts the result comment if that
// somehow never landed, but it must not reset status to
// waiting_approval or re-announce K5 -- Resume calls this unconditionally
// whenever an attempt already exists, including one a decision has long
// since passed. It still reports a status on that path, though: 'approved'
// and 'completed' are this engine's own values, not ones
// spike/harness's CheckI4 recognizes as recovered (see recoveredStatuses),
// so skipping the report entirely -- the naive fix for the
// backward-movement bug -- would make CheckI4 burn its full 30s timeout
// on every such resume instead of seeing an immediate recovered status.
func (e *engine) postComment(db *sql.DB, env *harness.Env, run harness.RunSpec) error {
	var postedInt int
	var currentStatus string
	if err := db.QueryRow(`SELECT posted, status FROM attempts WHERE attempt_id = ?`, run.AttemptID).Scan(&postedInt, &currentStatus); err != nil {
		return err
	}
	if postedInt == 0 {
		m := marker(run)
		already, err := markerAlreadyPostedHTTP(env.GitHubAddr, m)
		if err != nil {
			return err
		}
		if !already {
			body := fmt.Sprintf("result for %s <!-- onrise:%s -->", run.AttemptID, m)
			if err := postCommentHTTP(env.GitHubAddr, run.AttemptID, body); err != nil {
				return err
			}
		}
		if err := announce(env, "K4"); err != nil {
			return err
		}
		if err := withImmediateTx(db, func(tx *sql.Tx) error {
			_, err := tx.Exec(`UPDATE attempts SET posted = 1 WHERE attempt_id = ?`, run.AttemptID)
			return err
		}); err != nil {
			return err
		}
	}

	if currentStatus == "approved" || currentStatus == "completed" {
		reported := "running"
		if currentStatus == "completed" {
			reported = "succeeded"
		}
		return status(env, reported)
	}

	if err := withImmediateTx(db, func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE attempts SET status = 'waiting_approval' WHERE attempt_id = ?`, run.AttemptID)
		return err
	}); err != nil {
		return err
	}
	if err := announce(env, "K5"); err != nil {
		return err
	}
	return status(env, "waiting_approval")
}

// loadAttempt returns the recorded base/result commits for attemptID,
// found=false if no attempts row exists yet (a crash before K1 ever
// recorded one).
func loadAttempt(db *sql.DB, attemptID string) (base, result string, found bool, err error) {
	err = db.QueryRow(`SELECT base_commit, result_commit FROM attempts WHERE attempt_id = ?`, attemptID).Scan(&base, &result)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	return base, result, true, nil
}

// loadRunSpec reconstructs the RunSpec an earlier Start recorded for
// attemptID, for Approve, which the harness.Engine interface hands only
// an ApprovalDecision (no RunSpec) -- found=false if Start never ran for
// this attempt (finalize then has nothing to attach to).
func loadRunSpec(db *sql.DB, attemptID string) (harness.RunSpec, bool, error) {
	var runID, step string
	err := db.QueryRow(`SELECT run_id, step FROM attempts WHERE attempt_id = ?`, attemptID).Scan(&runID, &step)
	if errors.Is(err, sql.ErrNoRows) {
		return harness.RunSpec{}, false, nil
	}
	if err != nil {
		return harness.RunSpec{}, false, err
	}
	return harness.RunSpec{RunID: runID, Step: step, AttemptID: attemptID}, true, nil
}

// Resume reconciles the worktree an interruption may have left behind,
// then re-does whatever idempotent work Start did not finish, exactly as
// stub.Resume does: reset to the recorded result commit if one exists,
// else the base commit; redo the agent step if its result was never
// recorded; post the result comment if it never durably landed; apply any
// approval decision that was persisted but never counted; and, if a
// decision reached this attempt but the post-approval step never
// completed (e.g. a kill exactly at K6, after Approve stored and counted
// the decision but before it ran), complete that step exactly once.
func (e *engine) Resume(_ context.Context, env *harness.Env, run harness.RunSpec) error {
	if err := cleanupLeftoverProcesses(env); err != nil {
		return err
	}

	db, err := openDB(env.Home)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()

	base, result, found, err := loadAttempt(db, run.AttemptID)
	if err != nil {
		return err
	}
	if found {
		target := base
		if result != "" {
			target = result
		}
		if err := resetWorktreeTo(env.WorktreeDir, env.Home, target); err != nil {
			return err
		}
		if err := e.ensureResult(db, env, run, base); err != nil {
			return err
		}
		if err := e.postComment(db, env, run); err != nil {
			return err
		}
	}

	if err := applyApproval(db, env, run.AttemptID); err != nil {
		return err
	}
	if err := markApproved(db, run.AttemptID); err != nil {
		return err
	}
	return e.maybeRunPostApprovalStep(db, env, run.AttemptID)
}

// applyApproval counts every persisted decision for attemptID that has
// not already been counted (harness.ApprovalCounted/RecordApprovalCounted,
// the engine-neutral record CheckI3 reads), exactly once -- shared by
// Approve (the first time a decision is seen) and Resume (recovering from
// a kill anywhere around K6), so a decision is never double-counted
// regardless of which one a kill interrupted.
func applyApproval(db *sql.DB, env *harness.Env, attemptID string) error {
	rows, err := db.Query(`SELECT gate, approver, approved FROM approvals WHERE attempt_id = ?`, attemptID)
	if err != nil {
		return err
	}
	type decision struct {
		gate, approver string
		approved       bool
	}
	var decisions []decision
	for rows.Next() {
		var d decision
		var approvedInt int
		if err := rows.Scan(&d.gate, &d.approver, &approvedInt); err != nil {
			_ = rows.Close()
			return err
		}
		d.approved = approvedInt != 0
		decisions = append(decisions, d)
	}
	rowsErr := rows.Err()
	if err := rows.Close(); err != nil {
		return err
	}
	if rowsErr != nil {
		return rowsErr
	}

	for _, d := range decisions {
		counted, err := harness.ApprovalCounted(env.Home, d.gate, attemptID, d.approver)
		if err != nil {
			return err
		}
		if counted {
			continue
		}
		if err := harness.RecordApprovalCounted(env.Home, harness.ApprovalDecision{
			Gate: d.gate, Attempt: attemptID, Approver: d.approver, Approved: d.approved,
		}); err != nil {
			return err
		}
	}
	return nil
}

// markApproved moves attemptID's status to 'approved' once a decision has
// been persisted for it (a no-op if none has, or if the post-approval
// step already finished -- see runPostApprovalStep -- since 'completed'
// must never regress to 'approved'). Idempotent: setting the same status
// again is harmless, so both Approve and Resume call this unconditionally.
func markApproved(db *sql.DB, attemptID string) error {
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM approvals WHERE attempt_id = ?`, attemptID).Scan(&count); err != nil {
		return err
	}
	if count == 0 {
		return nil
	}
	return withImmediateTx(db, func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE attempts SET status = 'approved' WHERE attempt_id = ? AND status != 'completed'`, attemptID)
		return err
	})
}

// testKillPointPostApprovalCommentPosted is not one of the harness's
// public K1-K7 kill points -- spike/harness's killPointOrder and
// spike/cmd/recovery's validKillPoints never include it, so the
// 50-iteration sweep never selects it and it never appears in committed
// results. It exists only so upgrade_test.go can SIGKILL a real child
// process in the narrow window between finalize's own successful work
// (posting its comment, recording finalized_by) and runPostApprovalStep
// committing finalize_ran -- exercising the crash this reconciliation
// rule exists for without adding a new point to the harness's own
// public contract.
const testKillPointPostApprovalCommentPosted = "X-test-post-approval-comment-posted"

// runPostApprovalStep completes the post-approval step for run exactly
// once, ever: it checks finalize_ran first (idempotency -- this must
// behave the same whether called fresh from Approve or, after a kill
// exactly at K6, from a later Resume), runs the build-selected finalize
// step, then records that it ran (finalize_ran=1) and moves the attempt
// to its terminal 'completed' status in one transaction -- so "completed"
// is always an explicit, observed outcome, never confused with "the step
// hasn't run yet", whether finalize did real work or (the default build's
// no-op) nothing at all. finalize itself (finalize_v1.go/finalize_v2.go)
// is responsible for not re-posting its own comment on a retry here --
// each checks GitHub for its marker before posting -- since a crash can
// land after that comment is posted but before this function's own
// commit below.
func (e *engine) runPostApprovalStep(db *sql.DB, env *harness.Env, run harness.RunSpec) error {
	var finalizeRan int
	if err := db.QueryRow(`SELECT finalize_ran FROM attempts WHERE attempt_id = ?`, run.AttemptID).Scan(&finalizeRan); err != nil {
		return err
	}
	if finalizeRan != 0 {
		return nil
	}
	if err := finalize(env, run); err != nil {
		return err
	}
	if err := announce(env, testKillPointPostApprovalCommentPosted); err != nil {
		return err
	}
	return withImmediateTx(db, func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE attempts SET finalize_ran = 1, status = 'completed' WHERE attempt_id = ?`, run.AttemptID)
		return err
	})
}


// maybeRunPostApprovalStep runs runPostApprovalStep for attemptID if a
// decision has reached it (nothing to finalize otherwise -- the attempt
// is still waiting_approval, or was never started at all).
func (e *engine) maybeRunPostApprovalStep(db *sql.DB, env *harness.Env, attemptID string) error {
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM approvals WHERE attempt_id = ?`, attemptID).Scan(&count); err != nil {
		return err
	}
	if count == 0 {
		return nil
	}
	run, found, err := loadRunSpec(db, attemptID)
	if err != nil {
		return err
	}
	if !found {
		return nil
	}
	return e.runPostApprovalStep(db, env, run)
}

// Approve persists decision, applies it exactly once (applyApproval) and
// moves the attempt to 'approved', then announces K6 -- after the
// decision is stored, before the run resumes, per harness.Engine's
// contract -- and only then runs the post-approval step. A kill exactly
// at K6 lands after the decision is durably stored and counted but
// before that step has run; Resume completes it from there, exactly
// once (runPostApprovalStep's own idempotency, not a second mechanism).
func (e *engine) Approve(_ context.Context, env *harness.Env, decision harness.ApprovalDecision) error {
	db, err := openDB(env.Home)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()

	approvedInt := 0
	if decision.Approved {
		approvedInt = 1
	}
	if err := withImmediateTx(db, func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT OR REPLACE INTO approvals(gate, attempt_id, approver, approved) VALUES (?, ?, ?, ?)`,
			decision.Gate, decision.Attempt, decision.Approver, approvedInt)
		return err
	}); err != nil {
		return err
	}

	if err := applyApproval(db, env, decision.Attempt); err != nil {
		return err
	}
	if err := markApproved(db, decision.Attempt); err != nil {
		return err
	}

	if err := announce(env, "K6"); err != nil {
		return err
	}

	return e.maybeRunPostApprovalStep(db, env, decision.Attempt)
}

// Cancel announces K7 first -- cancellation is in progress, not finished
// -- then stops any process an earlier, interrupted Start left running.
func (e *engine) Cancel(_ context.Context, env *harness.Env, _ harness.RunSpec) error {
	if err := announce(env, "K7"); err != nil {
		return err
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

func marker(run harness.RunSpec) string {
	return run.RunID + "/" + run.Step + "/" + run.AttemptID
}

// --- fake GitHub HTTP client (I1) ---

type commentDTO struct {
	ID   string `json:"id"`
	Body string `json:"body"`
}

func postCommentHTTP(addr, id, body string) error {
	b, err := json.Marshal(commentDTO{ID: id, Body: body})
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

func getCommentsHTTP(addr string) ([]commentDTO, error) {
	resp, err := http.Get(addr + "/comments") //nolint:gosec // addr is the harness-controlled fake GitHub address, never external input
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	var out []commentDTO
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

func markerAlreadyPostedHTTP(addr, m string) (bool, error) {
	comments, err := getCommentsHTTP(addr)
	if err != nil {
		return false, err
	}
	for _, c := range comments {
		if harness.ExtractMarker(c.Body) == m {
			return true, nil
		}
	}
	return false, nil
}

// --- git worktree helpers (I2) ---

func runGit(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...) //nolint:gosec // dir is a harness-controlled worktree path, never external input
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=fakeagent", "GIT_AUTHOR_EMAIL=fakeagent@example.invalid",
		"GIT_COMMITTER_NAME=fakeagent", "GIT_COMMITTER_EMAIL=fakeagent@example.invalid",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %v: %w: %s", args, err, out)
	}
	return strings.TrimSpace(string(out)), nil
}

// initWorktreeRepo makes dir a git repo with one (possibly empty) commit,
// so there is always a real base commit to record.
func initWorktreeRepo(dir string) (commit string, err error) {
	if _, err := runGit(dir, "init", "-q"); err != nil {
		return "", err
	}
	if _, err := runGit(dir, "commit", "-q", "--allow-empty", "-m", "base"); err != nil {
		return "", err
	}
	return runGit(dir, "rev-parse", "HEAD")
}

// commitWorktree commits every change currently in dir and returns the
// new commit, leaving the worktree clean.
func commitWorktree(dir, msg string) (commit string, err error) {
	if _, err := runGit(dir, "add", "-A"); err != nil {
		return "", err
	}
	if _, err := runGit(dir, "commit", "-q", "--allow-empty", "-m", msg); err != nil {
		return "", err
	}
	return runGit(dir, "rev-parse", "HEAD")
}

// resetWorktreeTo discards anything uncommitted and anything committed
// past commit, returning dir to exactly that commit -- rule 3 of
// docs/MVP/tasks.md "Reconciling external effects". It refuses to run
// unless dir passes confineToHome, since `git reset --hard` plus
// `git clean -fd` destroy real, unrelated work if ever pointed outside
// this iteration's own worktree.
func resetWorktreeTo(dir, home, commit string) error {
	if err := confineToHome(dir, home); err != nil {
		return err
	}
	if _, err := runGit(dir, "reset", "--hard", commit); err != nil {
		return err
	}
	_, err := runGit(dir, "clean", "-fd")
	return err
}

// confineToHome refuses unless dir -- resolved through any symlinks --
// sits strictly inside home and is itself a git worktree's toplevel.
func confineToHome(dir, home string) error {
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

	toplevel, err := runGit(resolvedDir, "rev-parse", "--show-toplevel")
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
