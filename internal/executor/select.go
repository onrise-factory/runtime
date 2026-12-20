// Package executor selects the core.Executor for a run's sandbox
// level. Only level 0 is implemented; 1 and 2 are reserved for the
// later P4-03/P4-04 tasks.
package executor

import (
	"fmt"
	"path/filepath"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/executor/host"
)

// Select returns the core.Executor for level, backed by home (an
// ONRISE_HOME-shaped directory) for any per-run files it needs.
func Select(level int, blobs core.BlobStore, home string) (core.Executor, error) {
	switch level {
	case 0:
		return host.New(blobs, host.WithSettingsRoot(filepath.Join(home, "runs"))), nil
	default:
		return nil, fmt.Errorf("sandbox level %d is not available in this build", level)
	}
}
