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
		// Factory #100: this generic, plain-core.Executor selection is
		// deliberately NOT the real managed host launch's own
		// construction path. An earlier version of this comment
		// defaulted level 0 to host.WithFencedHome unconditionally; a
		// review of that change (PR #133) found it unsafe to treat as
		// the genuine default production path, for two independent
		// reasons this package alone cannot fix:
		//
		//   - core.Executor's own Run(ctx, input) signature carries no
		//     admission and no identity callback, so any holder of this
		//     return value could call Run directly on a WithFencedHome
		//     executor -- exactly the self-minting, admission-bypassing
		//     path host.WithManagedHost now exists to close off, which
		//     this generic selection cannot opt into without breaking
		//     every other level's uniform core.Executor contract; and
		//   - Pipeline.Run still leaves every attempt's engine_attempts
		//     row unmanaged (see pipeline.go's own comment on
		//     Pipeline.Run), so even a correctly admission-gated launch
		//     here would run under an attempt the engine's own verified
		//     crash-recovery proof (Engine.Recover's managed path) never
		//     covers -- a real gap, not yet closed.
		//
		// pipeline.NewManagedHostAgent is this codebase's one blessed,
		// hardened construction for the real launch: its Executor's Run
		// is disabled (host.WithManagedHost), so it can only ever launch
		// through RunAdmitted, gated on a fresh engine.Admission
		// Pipeline.Run's own admitter obtains from Engine.AdmitStepLaunch
		// for each exact step. A caller wiring the real pipeline path
		// uses that constructor directly as Options.Agent, not this
		// function; defaulting this generic selection to it, before the
		// attempt-level managed-admission prerequisite above is closed,
		// would silently reintroduce the exact gap PR #133 flagged.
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
