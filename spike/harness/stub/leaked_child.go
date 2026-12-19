package stub

import (
	"context"

	"github.com/onrise-factory/runtime/spike/harness"
)

func init() {
	harness.Register("stub-leaked-child", func() harness.Engine { return newLeakedChild() })
}

// leakedChildEngine never stops the fake agent's child on its kill path:
// Cancel announces K7 without killing anything recorded in procs.json (an
// I5 violation).
type leakedChildEngine struct {
	correctEngine
}

func newLeakedChild() *leakedChildEngine {
	return &leakedChildEngine{}
}

func (e *leakedChildEngine) Cancel(ctx context.Context, env *harness.Env, run harness.RunSpec) error {
	return announce(env, "K7")
}
