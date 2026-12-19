//go:build !dbosstepv2 && !dbosstepremoved

package dbos

// commentStepEnabled is v1's behavior (the default, untagged build):
// always post the result comment.
const commentStepEnabled = true

// agentStepExtra is v1's agent-step body: no extra action beyond the
// ordinary worktree edit runAgentStep already performs.
func agentStepExtra(string) error { return nil }

// postApprovalExtra is v1's post-approval step body: no extra action.
// Its argument is env.Home (review fix: never the worktree -- see
// engine.go's postApprovalStep doc), kept as an unnamed string here only
// to match version_v2.go's/version_v2_removedstep.go's signature.
func postApprovalExtra(string) error { return nil }
