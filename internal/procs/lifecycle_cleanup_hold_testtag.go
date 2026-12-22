//go:build procs_test_cleanup_hold

package procs

import (
	"os"
	"time"
)

// Built only with -tags procs_test_cleanup_hold, a tag no production,
// release or default build/test ever passes: only the throwaway
// testdata/cleanupholdhelper executable a test builds for itself uses
// it, never this module's own binary or test binary.

// testCleanupHoldTimeout bounds the rendezvous so a test that never
// releases the hold cannot deadlock this process.
const testCleanupHoldTimeout = 10 * time.Second

// var _ = installCleanupHoldHook() sets cleanupHoldHook (declared nil
// in lifecycle.go) from a var initializer, not an init func: all
// package var initializers finish before any init func runs,
// regardless of file order, and launch.go's own init dispatches
// straight into os.Exit the instant this process is re-exec'd, so the
// hook must already hold its value by then.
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
