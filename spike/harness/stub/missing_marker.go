package stub

import (
	"context"

	"github.com/onrise-factory/runtime/spike/harness"
)

func init() {
	harness.Register("stub-missing-marker", func() harness.Engine { return newMissingMarker() })
}

// missingMarkerEngine posts a GitHub comment without ever checking whether
// one with the same hidden marker already exists, so a resume after a
// crash at K4 posts a duplicate (an I1 violation).
type missingMarkerEngine struct {
	correctEngine
}

func newMissingMarker() *missingMarkerEngine {
	return &missingMarkerEngine{}
}

func (e *missingMarkerEngine) Start(ctx context.Context, env *harness.Env, run harness.RunSpec) error {
	if err := announce(env, "K1"); err != nil {
		return err
	}
	if env.AgentBinary != "" {
		if err := spawnAgent(env); err != nil {
			return err
		}
	}
	if err := announce(env, "K2"); err != nil {
		return err
	}
	if err := announce(env, "K3"); err != nil {
		return err
	}
	return e.postWithoutChecking(env, run)
}

func (e *missingMarkerEngine) Resume(ctx context.Context, env *harness.Env, run harness.RunSpec) error {
	return e.postWithoutChecking(env, run)
}

func (e *missingMarkerEngine) postWithoutChecking(env *harness.Env, run harness.RunSpec) error {
	if err := postComment(env, run, marker(run)); err != nil {
		return err
	}
	if err := announce(env, "K4"); err != nil {
		return err
	}
	if err := announce(env, "K5"); err != nil {
		return err
	}
	return status(env, "waiting_approval")
}
