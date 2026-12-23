//go:build linux || darwin

package ownership

import "errors"

// StepGrant is the one piece of evidence a caller hands to exactly the
// invocation it authorizes: the run, attempt and canonical step a fenced
// launch may act on, tied to the generation already durably bound for
// that attempt. It is a plain value, never stored on a shared object, so
// minting one for a given call confers no ambient authority anyone else
// can later reach for a different call.
//
// A StepGrant is not itself proof of anything: RunGranted always
// re-derives the durable generation for home/attempt and refuses unless
// it matches Generation exactly, so a forged or stale value can never
// pass on the strength of the struct alone.
type StepGrant struct {
	Run, Attempt, Step string
	Generation          uint64
}

// ErrNoStepGrant means the grant carries no proof at all: a zero
// Generation, which MintStepGrant never produces and Verify never
// accepts.
var ErrNoStepGrant = errors.New("ownership: no step grant for this launch")

// ErrStepGrantMismatch means the grant exists but does not name this
// exact run, attempt or step -- including a grant minted for a different
// stage of the very same attempt (e.g. "1/run_agent" presented for
// "0/run_agent").
var ErrStepGrantMismatch = errors.New("ownership: step grant does not match this launch")

// MintStepGrant packages run, attempt, step and generation for the one
// invocation it is about to be handed to: a single exact-matching value,
// rather than loose, independently reorderable arguments a future edit
// could mismatch. It mints nothing durable itself and confers no
// authority beyond naming generation -- the caller must already hold that
// value from a prior durable bind (BindGeneration/ReserveGeneration).
func MintStepGrant(run, attempt, step string, generation uint64) (StepGrant, error) {
	if run == "" || !validAttemptID(attempt) || step == "" || generation == 0 {
		return StepGrant{}, errors.New("ownership: incomplete step grant")
	}
	return StepGrant{Run: run, Attempt: attempt, Step: step, Generation: generation}, nil
}

// Verify reports whether g authorizes exactly this run, attempt and step.
// It never accepts a different step of the same attempt, a different
// attempt, or a different run, however many of the remaining fields
// happen to agree -- every field must match, not merely one of them.
func (g StepGrant) Verify(run, attempt, step string) error {
	if g.Generation == 0 {
		return ErrNoStepGrant
	}
	if g.Run != run || g.Attempt != attempt || g.Step != step {
		return ErrStepGrantMismatch
	}
	return nil
}
