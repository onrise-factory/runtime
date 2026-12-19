//go:build !dbosstepv2 && !dbosstepremoved

package dbos

// commentStepEnabled is v1's behavior (the default, untagged build):
// always post the result comment.
const commentStepEnabled = true

// agentStepExtra is v1's agent-step body: no extra action beyond the
// ordinary worktree edit runAgentStep already performs.
func agentStepExtra(string) error { return nil }
