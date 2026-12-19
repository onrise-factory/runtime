package stub

import (
	"context"

	"github.com/onrise-factory/runtime/spike/harness"
)

func init() {
	harness.Register("stub-double-approval", func() harness.Engine { return newDoubleApproval() })
}

// doubleApprovalEngine re-counts the persisted approval decision on Resume
// instead of checking whether it was already counted, so a resume after a
// crash at K6 counts the same approver twice for the same gate and attempt
// (an I3 violation).
type doubleApprovalEngine struct {
	correctEngine
}

func newDoubleApproval() *doubleApprovalEngine {
	return &doubleApprovalEngine{}
}

func (e *doubleApprovalEngine) Resume(ctx context.Context, env *harness.Env, run harness.RunSpec) error {
	decision, ok, err := loadDecision(env)
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	return countApproval(env, decision)
}
