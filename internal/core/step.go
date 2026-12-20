package core

// StepLabel says whether a step kind may be replayed automatically after an
// interrupted attempt, or must wait for a person.
type StepLabel string

const (
	// StepReplaySafe means the runtime may reset the worktree and rerun the
	// step after an interrupted attempt without risking a duplicated effect.
	StepReplaySafe StepLabel = "replay-safe"
	// StepRequiresHuman means an interrupted attempt of this step moves the
	// run to needs_reconcile instead of being replayed automatically.
	StepRequiresHuman StepLabel = "requires-human"
)

// StepKind identifies one kind of pipeline step.
type StepKind string

const (
	// StepPrepareWorktree resets the run's worktree to its base commit, so
	// replaying it after an interrupted attempt leaves no residue from the
	// interrupted run.
	StepPrepareWorktree StepKind = "prepare_worktree"
	// StepRunAgent starts the coding agent. In the MVP step order it
	// runs before commit, push, ensure_draft_pull_request and
	// post_status_comment, so an interrupted attempt is replayed before
	// any of those external effects exist.
	StepRunAgent StepKind = "run_agent"
	// StepCommit checks the branch's trailer for this attempt's ID before
	// committing, so replaying it does not create a duplicate commit.
	StepCommit StepKind = "commit"
	// StepPush uses --force-with-lease, so replaying it after a partial
	// push converges on the same branch state rather than racing it.
	StepPush StepKind = "push"
	// StepEnsureDraftPR looks up an existing pull request for the branch
	// before opening one, so replaying it does not open a duplicate.
	StepEnsureDraftPR StepKind = "ensure_draft_pull_request"
	// StepPostStatus searches for this attempt's hidden marker before
	// posting, so replaying it does not post the same comment twice.
	StepPostStatus StepKind = "post_status_comment"
)

// StepLabels maps every declared StepKind to its label. The six MVP kinds
// are all StepReplaySafe (Decision B): prepare_worktree resets cleanly to
// the base commit; run_agent runs before commit, push,
// ensure_draft_pull_request and post_status_comment in the MVP step
// order; those four are each idempotent on retry (trailer check,
// --force-with-lease, existing-PR lookup, hidden marker search).
var StepLabels = map[StepKind]StepLabel{
	StepPrepareWorktree: StepReplaySafe,
	StepRunAgent:        StepReplaySafe,
	StepCommit:          StepReplaySafe,
	StepPush:            StepReplaySafe,
	StepEnsureDraftPR:   StepReplaySafe,
	StepPostStatus:      StepReplaySafe,
}

// Label returns k's label and whether k is declared in StepLabels.
func (k StepKind) Label() (StepLabel, bool) {
	label, ok := StepLabels[k]
	return label, ok
}

// Step is one step within a Stage.
type Step struct {
	Kind StepKind
}
