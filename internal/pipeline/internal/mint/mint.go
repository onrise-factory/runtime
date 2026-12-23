// Package mint holds the only constructor for this subtree's step
// grants. Go's internal-import rule restricts importing this package
// to code rooted at internal/pipeline -- a compiler boundary, not
// convention -- so no code outside that subtree can ever construct a
// Grant. Everyone else -- host is the first one -- receives a Grant
// only as an opaque value, through internal/pipeline/grant's Verify.
package mint

import "errors"

// ErrMismatch means a grant does not authorize the launch it was
// checked against.
var ErrMismatch = errors.New("mint: grant does not match this launch")

// Grant binds one launch to its exact run, attempt and canonical step.
// Fields are unexported: nothing outside this package can construct, or
// forge, an equivalent value.
type Grant struct {
	run, attempt, step string
	generation         uint64
}

// Mint packages run, attempt, step and generation for the one
// invocation it is about to be handed to. Only code within
// internal/pipeline can reach this.
func Mint(run, attempt, step string, generation uint64) (Grant, error) {
	if run == "" || attempt == "" || step == "" || generation == 0 {
		return Grant{}, errors.New("mint: incomplete grant")
	}
	return Grant{run: run, attempt: attempt, step: step, generation: generation}, nil
}

// Verify reports whether g authorizes exactly run, attempt and step,
// given actualGeneration -- a value the caller must have read
// independently of g (ownership.ReadGeneration, never trusted from g
// alone).
func (g Grant) Verify(run, attempt, step string, actualGeneration uint64) error {
	if g.generation == 0 || actualGeneration == 0 || g.generation != actualGeneration {
		return ErrMismatch
	}
	if g.run != run || g.attempt != attempt || g.step != step {
		return ErrMismatch
	}
	return nil
}
