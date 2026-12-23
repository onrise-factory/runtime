package engine

import (
	"context"
	"errors"
	"os"

	"github.com/onrise-factory/runtime/internal/ownership"
)

// ErrStepNotAdmitted means AdmitStepLaunch found no genuine evidence for
// this run/attempt/step: no matching Store row, no bound generation, a
// non-canonical step, or a step already launched.
var ErrStepNotAdmitted = errors.New("engine: step launch not admitted")

// AdmitStepLaunch is the one trusted check a per-step grant may be
// minted from. A durably bound generation alone is not authority --
// ownership.BindGeneration mints on demand for any attempt string, so
// its mere existence proves nothing. AdmitStepLaunch instead requires a
// real attempts row for runID/attemptID/baseCommit (written by this
// Engine's own Start, never a caller's claim), a durably bound
// generation (read-only), step among this attempt's own declared
// canonical steps, and no prior launch directory for it. Each check
// reads state this Engine already owns; none can be satisfied by a
// caller that only knows plausible strings.
func (e *Engine) AdmitStepLaunch(ctx context.Context, runID, attemptID, baseCommit, step string) (uint64, error) {
	var dbBaseCommit string
	if err := e.db.QueryRowContext(ctx, `SELECT base_commit FROM attempts WHERE id = ? AND run_id = ?`, attemptID, runID).Scan(&dbBaseCommit); err != nil || dbBaseCommit != baseCommit {
		return 0, ErrStepNotAdmitted
	}
	generation, ok, err := ownership.ReadGeneration(e.home, attemptID)
	if err != nil {
		return 0, err
	}
	if !ok {
		return 0, ErrStepNotAdmitted
	}
	steps, err := e.managedLaunchSteps()
	if err != nil {
		return 0, err
	}
	admitted := false
	for _, s := range steps {
		if s == step {
			admitted = true
			break
		}
	}
	if !admitted {
		return 0, ErrStepNotAdmitted
	}
	launchDir, err := ownership.LaunchDir(e.home, attemptID, step)
	if err != nil {
		return 0, err
	}
	if _, statErr := os.Stat(launchDir); statErr == nil {
		return 0, ErrStepNotAdmitted
	} else if !os.IsNotExist(statErr) {
		return 0, statErr
	}
	return generation, nil
}
