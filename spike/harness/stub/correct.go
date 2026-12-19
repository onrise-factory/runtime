package stub

import (
	"context"
	"time"

	"github.com/onrise-factory/runtime/spike/harness"
)

func init() {
	harness.Register("stub", func() harness.Engine { return newCorrect() })
}

// correctEngine behaves correctly at every kill point: it checks the hidden
// marker before posting a comment, counts an approval at most once per
// gate+attempt, and stops the fake agent's child on Cancel.
type correctEngine struct{}

func newCorrect() *correctEngine {
	return &correctEngine{}
}

func (e *correctEngine) Start(ctx context.Context, env *harness.Env, run harness.RunSpec) error {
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
	return e.postIfNeeded(env, run)
}

func (e *correctEngine) Resume(ctx context.Context, env *harness.Env, run harness.RunSpec) error {
	if err := e.postIfNeeded(env, run); err != nil {
		return err
	}
	return e.recountIfNeeded(env)
}

func (e *correctEngine) postIfNeeded(env *harness.Env, run harness.RunSpec) error {
	m := marker(run)
	posted, err := markerAlreadyPosted(env, m)
	if err != nil {
		return err
	}
	if !posted {
		if err := postComment(env, run, m); err != nil {
			return err
		}
	}
	if err := announce(env, "K4"); err != nil {
		return err
	}
	if err := announce(env, "K5"); err != nil {
		return err
	}
	return status(env, "waiting_approval")
}

func (e *correctEngine) recountIfNeeded(env *harness.Env) error {
	decision, ok, err := loadDecision(env)
	if err != nil || !ok {
		return err
	}
	return countIfNotCounted(env, decision)
}

func countIfNotCounted(env *harness.Env, decision harness.ApprovalDecision) error {
	counted, err := approvalAlreadyCounted(env, decision)
	if err != nil {
		return err
	}
	if counted {
		return nil
	}
	return countApproval(env, decision)
}

func (e *correctEngine) Approve(ctx context.Context, env *harness.Env, decision harness.ApprovalDecision) error {
	if err := persistDecision(env, decision); err != nil {
		return err
	}
	if err := announce(env, "K6"); err != nil {
		return err
	}
	return countIfNotCounted(env, decision)
}

func (e *correctEngine) Cancel(ctx context.Context, env *harness.Env, run harness.RunSpec) error {
	entries, err := readProcs(env)
	if err != nil {
		return err
	}

	// Kill the agent's child first while the agent is still alive, so the
	// agent's own blocked Wait() reaps it immediately instead of leaving a
	// zombie for an unrelated subreaper to notice on its own schedule.
	for _, p := range entries {
		if p.Role == "agent-child" {
			if err := killPID(p.PID); err != nil {
				return err
			}
		}
	}
	waitAgentExit(env, 2*time.Second)

	// Fall back to killing anything still recorded (the agent itself, if
	// it did not exit on its own once its child died).
	for _, p := range entries {
		if p.Role != "agent-child" {
			if err := killPID(p.PID); err != nil {
				return err
			}
		}
	}

	return announce(env, "K7")
}

func announce(env *harness.Env, kp string) error {
	if env.Announce == nil {
		return nil
	}
	return env.Announce(harness.KillPoint(kp))
}

func status(env *harness.Env, s string) error {
	if env.Status == nil {
		return nil
	}
	return env.Status(s)
}
