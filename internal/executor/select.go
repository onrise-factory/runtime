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
		// Factory #100's activation: every level-0 selection is the real
		// fenced host launch (host.WithFencedHome) by default, with no
		// flag or test-only switch. pipeline.HostAgent is the production
		// Agent that reaches it through host.Executor.RunAdmitted, gated
		// on a fresh engine.Admission compositeExecutor's own admitter
		// obtains from Engine.AdmitStepLaunch for each exact step; a
		// caller that only needs a plain core.Executor (every existing
		// one of this package's own tests included) still gets the same
		// fenced launch, since WithFencedHome's own Run path derives its
		// launch evidence independently of that activation.
		return host.New(blobs, host.WithSettingsRoot(filepath.Join(home, "runs")), host.WithFencedHome(home)), nil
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
