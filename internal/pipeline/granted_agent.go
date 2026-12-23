package pipeline

import (
	"context"
	"errors"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/executor/host"
	"github.com/onrise-factory/runtime/internal/pipeline/grant"
	"github.com/onrise-factory/runtime/internal/procs"
)

// GrantedAgent is the production Agent for a managed attempt's real host
// launch: a thin bridge from a *host.Executor into this package's Agent
// interface. It never mints its own authorization: Run, required by the
// Agent interface, always refuses; the only legitimate entry to Exec is
// RunStep, called exclusively by compositeExecutor with a grant it
// minted via internal/pipeline/internal/mint, which GrantedAgent cannot import.
type GrantedAgent struct {
	Exec *host.Executor
}

var _ Agent = (*GrantedAgent)(nil)

// errGrantedAgentRequiresGrant is returned by Run: GrantedAgent has no
// way to obtain a trusted grant from the plain Agent interface's own
// arguments, and must never fabricate one to compensate.
var errGrantedAgentRequiresGrant = errors.New("pipeline: GrantedAgent requires a trusted grant; call RunStep via compositeExecutor, not Run")

// Run always fails: see errGrantedAgentRequiresGrant.
func (a *GrantedAgent) Run(context.Context, core.StepInput, func(procs.Identity)) (core.StepResult, error) {
	return core.StepResult{}, errGrantedAgentRequiresGrant
}

// RunStep is the grant-bound entry point: g must already name exactly
// input's own run, attempt and step. a.Exec.RunGranted independently
// re-verifies g against home's own durable generation before anything
// runs; RunStep itself trusts nothing about g beyond passing it through.
func (a *GrantedAgent) RunStep(ctx context.Context, input core.StepInput, g grant.Grant) (core.StepResult, error) {
	return a.Exec.RunGranted(ctx, input, g)
}
