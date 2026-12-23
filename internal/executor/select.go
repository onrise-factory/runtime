// Package executor selects the core.Executor for a run's sandbox
// level.
package executor

import (
	"fmt"
	"path/filepath"

	"github.com/onrise-factory/runtime/internal/config"
	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/executor/host"
	"github.com/onrise-factory/runtime/internal/executor/sbx"
	"github.com/onrise-factory/runtime/internal/executor/srt"
)

// Select returns the core.Executor for level, backed by home (an
// ONRISE_HOME-shaped directory) for any per-run files it needs.
func Select(level int, blobs core.BlobStore, home string, stores ...core.Store) (core.Executor, error) {
	switch level {
	case 0:
		// Factory #100: the real fenced host launch (host.WithFencedHome)
		// is deliberately not wired in here yet. It stays available as
		// an explicit, opt-in Executor option -- this package's own
		// callers can already construct it directly -- but defaulting
		// every level-0 selection to it is the next atomic activation,
		// landed together with a production Agent that actually reaches
		// it (through its own managed-startup bridge, not yet exposed)
		// and replay safety that covers every attempt, not just the
		// current one.
		return host.New(blobs, host.WithSettingsRoot(filepath.Join(home, "runs"))), nil
	case 1:
		store, err := config.Load(config.WithHome(home))
		if err != nil {
			return nil, err
		}
		domains, err := store.SRTAllowedDomains()
		if err != nil {
			return nil, err
		}
		selected, err := srt.New(blobs, home, domains)
		if err != nil {
			return nil, err
		}
		return selected, nil
	case 2:
		store, err := config.Load(config.WithHome(home))
		if err != nil {
			return nil, err
		}
		hosts, err := store.AllowHosts()
		if err != nil {
			return nil, err
		}
		var attemptStore core.Store
		if len(stores) != 0 {
			attemptStore = stores[0]
		}
		selected, err := sbx.New(blobs, attemptStore, hosts)
		if err != nil {
			return nil, err
		}
		return selected, nil
	default:
		return nil, fmt.Errorf("sandbox level %d is not available in this build", level)
	}
}
