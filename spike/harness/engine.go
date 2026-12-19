package harness

import (
	"context"
	"math/rand"
)

// RunSpec identifies one attempt. RunID, Step and AttemptID are derived
// deterministically from the seed, kill point and iteration driving this
// attempt, so the same triple always reproduces the same identifiers. The
// triple is also what the hidden GitHub marker encodes (docs/MVP/tasks.md
// "Reconciling external effects" rule 4): `<!-- onrise:run/step/attempt -->`.
type RunSpec struct {
	RunID     string
	Step      string
	AttemptID string
}

// ApprovalDecision is one approval or rejection delivered to a run that is
// waiting at K5.
type ApprovalDecision struct {
	Gate     string `json:"gate"`
	Attempt  string `json:"attempt"`
	Approver string `json:"approver"`
	Approved bool   `json:"approved"`
}

// Env gives an Engine the fakes and the kill-point channel for one attempt.
// Home is a fresh temp ONRISE_HOME-shaped directory per iteration.
type Env struct {
	Home        string
	GitHubAddr  string
	AgentBinary string
	WorktreeDir string
	Rand        *rand.Rand
	Announce    func(KillPoint) error
	Status      func(status string) error
}

// Engine is one workflow-engine implementation under test. Every method must
// uphold the guarantee documented on it, independent of which engine
// implementation produced the on-disk state the harness inspects afterward.
type Engine interface {
	// Start begins a new run from a clean worktree. It must record intent
	// — the attempt id and the worktree's base commit (docs/MVP/tasks.md
	// "Reconciling external effects" rule 1) — before announcing K1, call
	// Env.Announce at K2 while the agent process is running, change the
	// worktree and announce K3 before recording the result commit, at K4
	// after GitHub accepted the comment but before the runtime recorded
	// it, and at K5 once the run is waiting for approval. Start is called
	// at most once per attempt; every call after a restart uses Resume,
	// even for an attempt Start never finished.
	Start(ctx context.Context, env *Env, run RunSpec) error

	// Resume continues a run using only state recorded under Env.Home and
	// in the fake GitHub log — never in-memory state from a prior process.
	// Resume must be idempotent under a crash at any kill point: it must
	// not repeat an external effect (duplicate comment, double-counted
	// approval, a second agent child) and must reach the state Start would
	// have reached without the crash. In particular it must return the
	// worktree to its recorded base commit, or its recorded result commit
	// if that was saved, discarding anything else (rule 3), and must stop
	// any process an earlier, interrupted attempt left running (rule 2).
	// If no result was ever recorded, Resume must never continue as
	// though one existed — post the result comment, apply an approval
	// meant for it — before either redoing the work from the worktree's
	// now-reconciled base commit, or marking the run needs_reconcile:
	// either is acceptable, but one of them is required.
	Resume(ctx context.Context, env *Env, run RunSpec) error

	// Approve delivers one approval decision for a run waiting at K5. It
	// must persist the decision, then apply it — recording it with
	// RecordApprovalCounted under CountedApprovalsPath(env.Home), the
	// engine-neutral record CheckI3 reads — exactly once, before
	// announcing K6 (after the decision is stored, before the run
	// resumes). A decision already recorded as counted for this
	// gate+attempt+approver must never be recorded again, including on a
	// later Resume for the same decision: being delivered more than once
	// is not itself a violation, but counting it more than once is (I3).
	Approve(ctx context.Context, env *Env, decision ApprovalDecision) error

	// Cancel stops an in-progress run. It must announce K7 first — cancel
	// is in progress, not finished — then stop every process the run
	// started (I5), including one left running by an earlier crash in a
	// process that no longer exists; Cancel is a no-op returning nil on a
	// run that is already cancelled or terminal.
	Cancel(ctx context.Context, env *Env, run RunSpec) error
}
