package pipeline

import (
	"context"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/engine"
	"github.com/onrise-factory/runtime/internal/executor/host"
	"github.com/onrise-factory/runtime/internal/procs"
)

// HostAgent bridges a *host.Executor -- executor.Select(0)'s own real,
// fenced-by-default launch path -- into this package's Agent and
// AdmittedAgent contracts, so compositeExecutor's real, engine-admitted
// launch (RunAdmitted) is reachable through the ordinary Options.Agent
// field, with no separate construction path. Run exists only to satisfy
// Agent for a caller that constructs a Pipeline without ever wiring an
// admitter (engine.Open failed, or this attempt is not managed): it
// still runs through *host.Executor's own Run, which is fenced whenever
// WithFencedHome configured it, independently of admission.
type HostAgent struct{ Exec *host.Executor }

func (a HostAgent) Run(ctx context.Context, input core.StepInput, _ func(procs.Identity)) (core.StepResult, error) {
	return a.Exec.Run(ctx, input)
}

// RunAdmitted trusts admission read-only, never minting or re-deriving
// either of its own values: it is exactly *host.Executor.RunAdmitted,
// Factory #100's one production entry point for a step launch this
// package itself does not authorize.
func (a HostAgent) RunAdmitted(ctx context.Context, input core.StepInput, admission engine.Admission) (core.StepResult, error) {
	return a.Exec.RunAdmitted(ctx, input, admission)
}
