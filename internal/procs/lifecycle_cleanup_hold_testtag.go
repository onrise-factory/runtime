//go:build procs_test_cleanup_hold

package procs

import (
	"os"
	"time"
)

// This file exists only when built with -tags procs_test_cleanup_hold, a
// tag no production, release, or default `go build`/`go test` ever
// passes. It is compiled into one place only: the throwaway, test-only
// executable a test builds for itself (see
// testdata/cleanupholdhelper), never the module's own binary or its own
// test binary. The os.Getenv read below, naming TestCleanupHoldFIFOEnv
// (defined in lifecycle.go, present in every build as an inert string),
// is therefore absent, not merely unset, from anything that actually
// ships or that an ordinary gate run compiles.

// testCleanupHoldTimeout bounds the rendezvous below so a test that
// never releases the hold (a bug, a panic, an aborted run) cannot
// deadlock this process: the real cleanup always eventually proceeds,
// it is only ever held, never stuck.
const testCleanupHoldTimeout = 10 * time.Second

// var _ = installCleanupHoldHook() assigns cleanupHoldHook (declared,
// nil, in lifecycle.go) from a var initializer rather than an init
// func, deliberately: every package-level var initializer across
// every file in a package completes before any init func body runs,
// regardless of file name order. launch.go's own init dispatches
// straight into runLaunchParent (and os.Exit) the instant this
// process is re-exec'd with launchParentArg, so the hook must already
// hold its real value by then -- an init func here, racing file order
// against launch.go's, would not reliably beat it.
var _ = installCleanupHoldHook()

func installCleanupHoldHook() bool {
	cleanupHoldHook = func() {
		path := os.Getenv(TestCleanupHoldFIFOEnv)
		if path == "" {
			return
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			f, err := os.Open(path) //nolint:gosec // test-only build, named by this process's own inherited environment, never shipped
			if err != nil {
				return
			}
			defer func() { _ = f.Close() }()
			var buf [1]byte
			_, _ = f.Read(buf[:])
		}()
		select {
		case <-done:
		case <-time.After(testCleanupHoldTimeout):
		}
	}
	return true
}
