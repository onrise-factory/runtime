package pipeline

import (
	"context"
	"fmt"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/executor/host"
	"github.com/onrise-factory/runtime/internal/ownership"
	"github.com/onrise-factory/runtime/internal/procs"
)

// GrantedAgent is the production Agent for a managed attempt's real host
// launch: a thin bridge from a *host.Executor, constructed with
// host.WithFencedHome, into this package's own Agent interface -- the
// production counterpart of the test-only executorAdapter, which hands
// Exec.Run every input string verbatim and trusts them alone.
//
// Every call mints a fresh ownership.StepGrant scoped to exactly this
// call's own RunID/AttemptID/StepID, using whatever generation is
// already durably bound for that attempt (never a value GrantedAgent
// invents), and hands that grant to Exec.RunGranted directly as a call
// argument -- never stored on Exec itself, never reused for another
// call. A GrantedAgent carries no per-attempt state of its own, so one
// instance is safe to share across every attempt a Pipeline runs.
type GrantedAgent struct {
	Exec *host.Executor
}

var _ Agent = (*GrantedAgent)(nil)

// Run implements this package's Agent interface. The identity callback is
// never invoked: a fenced launch's replay evidence lives entirely in its
// own ownership.Record (see ownership_recovery.go), not the
// identitiesFile mechanism the unfenced path uses, so there is nothing
// here for the callback to usefully receive.
func (a *GrantedAgent) Run(ctx context.Context, input core.StepInput, _ func(procs.Identity)) (core.StepResult, error) {
	home := a.Exec.FencedHome()
	if home == "" {
		return core.StepResult{}, fmt.Errorf("%w: fenced home must not be empty", host.ErrFencedStartup)
	}
	// Minting looks up the attempt's own durable generation independently
	// of whatever Pipeline.Run's prelaunch check once saw: if nothing was
	// ever bound (fresh == true), there is no legitimate grant to mint at
	// all, and this call must never be the one to mint it -- that would
	// let an ordinary agent launch self-admit the very proof RunGranted
	// is supposed to check against.
	generation, fresh, err := ownership.ReserveGeneration(home, input.AttemptID)
	if err != nil {
		return core.StepResult{}, err
	}
	if fresh {
		return core.StepResult{}, fmt.Errorf("%w: attempt %s has no durably bound generation yet", ownership.ErrNoStepGrant, input.AttemptID)
	}
	grant, err := ownership.MintStepGrant(input.RunID, input.AttemptID, input.StepID, generation)
	if err != nil {
		return core.StepResult{}, err
	}
	return a.Exec.RunGranted(ctx, input, grant)
}
