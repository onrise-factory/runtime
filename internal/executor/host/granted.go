package host

import (
	"context"
	"fmt"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/ownership"
)

// RunGranted is the exact-step-bound entry point for a managed launch. It
// requires grant to name precisely this call's own run, attempt and
// canonical step; re-derives home's own durable generation for
// input.AttemptID independently, rather than trusting grant.Generation on
// its own; and only once both checks hold does it derive and run the
// fenced launch -- exactly like Run's own WithFencedHome path, but never
// from input's AttemptID/StepID strings alone.
//
// Unlike WithFencedHome's ambient mode (Run, via deriveFencedLaunch), which
// accepts any caller that supplies an AttemptID and StepID, RunGranted is
// for a caller that already holds engine-authorized evidence of exactly
// which step is allowed to launch right now -- pipeline's GrantedAgent is
// the first one -- and wants the host layer to refuse anything else,
// including a grant that only disagrees on which stage of the same
// attempt it names. It never falls back to deriveFencedLaunch's
// grant-less derivation, and it never falls back to an unfenced launch:
// a missing or mismatched grant, or a generation RunGranted cannot
// independently confirm was already durably bound, is always a hard
// failure, reported through ErrFencedStartup like every other startup
// failure on this path.
func (e *Executor) RunGranted(ctx context.Context, input core.StepInput, grant ownership.StepGrant) (core.StepResult, error) {
	if e.fencedHome == "" {
		return core.StepResult{}, fmt.Errorf("%w: fenced home must not be empty", ErrFencedStartup)
	}
	if err := grant.Verify(input.RunID, input.AttemptID, input.StepID); err != nil {
		return core.StepResult{}, fmt.Errorf("%w: %w", ErrFencedStartup, err)
	}
	// Re-read the durable generation rather than trusting grant.Generation
	// by itself: fresh == true means no generation existed for this
	// attempt before this very call, which a legitimate grant can never
	// claim (BindGeneration must already have run, during the attempt's
	// own prelaunch check, before any grant naming that attempt can
	// exist) -- exactly the stale-grant-after-a-failed-prelaunch case
	// this guards against, and also the case where grant.Generation was
	// simply fabricated.
	actual, fresh, err := ownership.ReserveGeneration(e.fencedHome, input.AttemptID)
	if err != nil {
		return core.StepResult{}, fmt.Errorf("%w: %w", ErrFencedStartup, err)
	}
	if fresh || actual != grant.Generation {
		return core.StepResult{}, fmt.Errorf("%w: %w", ErrFencedStartup, ownership.ErrStepGrantMismatch)
	}

	claudePath, err := e.resolveClaudePath()
	if err != nil {
		return core.StepResult{}, err
	}
	cliVersion := e.captureVersion(ctx, claudePath)
	if result, err := e.putRunMetadata(ctx, input, cliVersion); err != nil {
		return result, err
	}
	cmd, err := e.buildCmd(claudePath, input)
	if err != nil {
		return core.StepResult{}, err
	}
	fenced, err := e.deriveGrantedFencedLaunch(input, claudePath, actual)
	if err != nil {
		return core.StepResult{}, err
	}
	return e.runFenced(ctx, input, cmd, cliVersion, fenced)
}
