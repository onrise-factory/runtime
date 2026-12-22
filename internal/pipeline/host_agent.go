package pipeline

import (
	"context"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/procs"
)

// HostAgent bridges a sandbox-level core.Executor -- executor.Select's
// own return value, the production entry point this package's own
// caller selects by sandbox level -- into this package's Agent interface:
// Options.Agent's production default, no flag. It forwards the StepInput
// compositeExecutor.Run already builds -- RunID/StepID/AttemptID included
// -- unchanged, so the selected executor sees exactly the IDs this
// package's own blob keys and (at level 0) ownership launch directories
// are keyed by. A caller that injects its own Agent (a fake in a test, or
// a different sandbox strategy) never goes through this type, so neither
// is ever broken by it.
//
// NewHostAgent takes an already-selected core.Executor, rather than
// calling executor.Select itself: that package in turn reaches every
// sandbox backend (host, srt, sbx), one of which already depends on this
// package for its own integration sample test, so this package importing
// it directly would be a real import cycle, not merely an unwanted one.
// The caller that wires Options.Agent -- the one place a sandbox level is
// actually chosen -- calls executor.Select and passes the result here.
type HostAgent struct {
	Exec core.Executor
}

// NewHostAgent wraps exec (executor.Select's own return value) as an Agent.
func NewHostAgent(exec core.Executor) *HostAgent {
	return &HostAgent{Exec: exec}
}

// Run forwards input to the selected executor unchanged. Identity capture
// (onIdentity) is not available through core.Executor's own interface, so
// it is never called here; a caller that needs it keeps injecting its own
// Agent instead of this bridge.
func (a *HostAgent) Run(ctx context.Context, input core.StepInput, _ func(procs.Identity)) (core.StepResult, error) {
	return a.Exec.Run(ctx, input)
}
