package host

import (
	"context"
	"fmt"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/ownership"
	"github.com/onrise-factory/runtime/internal/pipeline/grant"
)

// RunGranted is the exact-step-bound entry point for a managed launch. g
// must already name precisely this call's own run, attempt and canonical
// step: g's only constructor lives in internal/pipeline/internal/mint, a
// package Go's internal-import rule makes importable solely from
// internal/pipeline, so nothing outside that subtree -- this package
// included -- can mint one. RunGranted also never trusts g.Generation by
// itself: it independently reads home's durable state with
// ownership.ReadGeneration (a pure read, no mint-on-absent) and refuses
// unless that value matches g exactly. A missing/mismatched grant or an
// unbound generation is always a hard failure (ErrFencedStartup); it
// never falls back to an unfenced or grant-less launch. Every durable
// side effect, including the launch directory itself and the metadata
// blob RunGranted writes, is deferred past an already-cancelled ctx and
// until procs.LaunchFenced's own ownership.Reserve has already
// authorized this exact launch as the sole, non-duplicate one.
func (e *Executor) RunGranted(ctx context.Context, input core.StepInput, g grant.Grant) (core.StepResult, error) {
	if e.fencedHome == "" {
		return core.StepResult{}, fmt.Errorf("%w: fenced home must not be empty", ErrFencedStartup)
	}
	if err := ctx.Err(); err != nil {
		return core.StepResult{}, fmt.Errorf("%w: %w", ErrFencedStartup, err)
	}
	actual, ok, err := ownership.ReadGeneration(e.fencedHome, input.AttemptID)
	if err != nil {
		return core.StepResult{}, fmt.Errorf("%w: %w", ErrFencedStartup, err)
	}
	if !ok {
		return core.StepResult{}, fmt.Errorf("%w: attempt %s has no durably bound generation", ErrFencedStartup, input.AttemptID)
	}
	if err := grant.Verify(g, input.RunID, input.AttemptID, input.StepID, actual); err != nil {
		return core.StepResult{}, fmt.Errorf("%w: %w", ErrFencedStartup, err)
	}

	claudePath, err := e.resolveClaudePath()
	if err != nil {
		return core.StepResult{}, err
	}
	cliVersion := e.captureVersion(ctx, claudePath)
	cmd, err := e.buildCmd(claudePath, input)
	if err != nil {
		return core.StepResult{}, err
	}
	fenced, err := e.deriveGrantedFencedLaunch(input, claudePath, actual)
	if err != nil {
		return core.StepResult{}, err
	}
	// writeMetadata runs only once runFenced confirms this exact launch
	// is authorized, never a duplicate or a losing concurrent racer.
	writeMetadata := func() error {
		_, err := e.putRunMetadata(ctx, input, cliVersion)
		return err
	}
	return e.runFenced(ctx, input, cmd, cliVersion, fenced, writeMetadata)
}
