// Command cleanupholdhelper is a test-only executable, never part of
// this module's build graph (testdata is skipped by every Go tool's
// package discovery). A test builds it with the
// procs_test_cleanup_hold tag and points
// procs.SetLaunchParentExecutableForTest at the result: importing
// internal/procs alone gives it the real re-exec dispatch plus, only
// because of that tag, the bounded cleanup-hold rendezvous. main never
// runs when re-exec'd: procs' own init calls os.Exit first.
package main

import (
	_ "github.com/onrise-factory/runtime/internal/procs"
)

func main() {}
