package scenario

import (
	"errors"
	"fmt"
	"math"
)

// ErrInvalidThreshold is wrapped into the error Evaluate returns when
// the effective threshold (Params.Threshold if non-nil, else the
// suite's own minSatisfaction) is NaN or outside [0, 1]. Checked
// before any worktree or output directory is created.
var ErrInvalidThreshold = errors.New("scenario: invalid satisfaction threshold")

// effectiveThreshold returns the threshold Satisfaction is compared
// against: stage if non-nil (including a pointer to exactly 0.0, a
// stage value that still counts as set), else suiteDefault. The
// chosen value is rejected as ErrInvalidThreshold if it is NaN or
// outside [0, 1].
func effectiveThreshold(stage *float64, suiteDefault float64) (float64, error) {
	v := suiteDefault
	if stage != nil {
		v = *stage
	}
	if math.IsNaN(v) || v < 0 || v > 1 {
		return 0, fmt.Errorf("scenario: threshold %v is outside [0, 1]: %w", v, ErrInvalidThreshold)
	}
	return v, nil
}
