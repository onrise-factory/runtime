package pipeline

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/engine"
	"github.com/onrise-factory/runtime/internal/executor/host"
	"github.com/onrise-factory/runtime/internal/procs"
)

// HostAgent bridges a *host.Executor into this package's Agent and
// AdmittedAgent contracts, so compositeExecutor's real, engine-admitted
// launch (RunAdmitted) is reachable through the ordinary Options.Agent
// field, with no separate construction path. Run exists only to satisfy
// Agent for a caller that constructs a Pipeline without ever wiring an
// admitter (engine.Open failed, or this attempt is not managed): for a
// plain HostAgent (Exec built with WithFencedHome alone, never
// WithManagedHost), it still runs through *host.Executor's own Run,
// fenced exactly as before, independently of admission -- the behavior
// every pre-existing caller of this type keeps. NewManagedHostAgent's
// Exec always refuses Run instead (host.ErrManagedHost): the one
// production, managed-host construction this package offers has no
// such fallback at all, by design -- see NewManagedHostAgent.
type HostAgent struct{ Exec *host.Executor }

// NewManagedHostAgent is the one blessed constructor for a genuinely
// managed host agent: the Executor it returns can only ever launch a
// step through RunAdmitted (host.WithManagedHost disables its own
// Run), bound to home as the real fenced launch's own ownership root
// (host.WithFencedHome). Nothing else in this codebase builds a
// managed host's *host.Executor; a caller that wants the real,
// engine-admitted launch uses this, and only this, construction --
// "no direct/wrapped alternate launch under managed host" holds
// because there is exactly one way to get one. Pairing this agent
// with a Pipeline whose engine was never opened with the prerequisite
// this package's own pipeline.go documents (see Pipeline.Run) is a
// caller error this agent's own Run surfaces immediately, never a
// silent unfenced launch.
func NewManagedHostAgent(blobs core.BlobStore, home string, opts ...host.Option) HostAgent {
	base := []host.Option{
		host.WithSettingsRoot(filepath.Join(home, "runs")),
		host.WithFencedHome(home),
		host.WithManagedHost(),
	}
	return HostAgent{Exec: host.New(blobs, append(base, opts...)...)}
}

func (a HostAgent) Run(ctx context.Context, input core.StepInput, _ func(procs.Identity)) (core.StepResult, error) {
	return a.Exec.Run(ctx, input)
}

// RunAdmitted is exactly *host.Executor.RunAdmitted, Factory #100's
// one production entry point for a step launch this package itself
// does not authorize. admitter is typed as engine.StepAdmitter only
// because compositeExecutor's own field is (see AdmittedAgent); this
// method requires the concrete *engine.Engine that production always
// assigns there -- anything else is refused here, before it ever
// reaches host.Executor's own, equally concrete parameter.
func (a HostAgent) RunAdmitted(ctx context.Context, input core.StepInput, admitter engine.StepAdmitter, baseCommit string) (core.StepResult, error) {
	eng, ok := admitter.(*engine.Engine)
	if !ok || eng == nil {
		return core.StepResult{}, fmt.Errorf("pipeline: admitter is not a genuine *engine.Engine")
	}
	return a.Exec.RunAdmitted(ctx, input, eng, baseCommit)
}
