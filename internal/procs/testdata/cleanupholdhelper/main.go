// Command cleanupholdhelper is a test-only executable, never part of
// this module's own build graph (it lives under testdata, which every
// Go tool -- build, vet, test, lint -- skips for package discovery).
// A test builds it on demand, with the procs_test_cleanup_hold tag,
// into a temp file, and points procs.launchParentExecutableFn at the
// result: importing internal/procs for its side effect alone gives
// this binary the exact same re-exec dispatch (and, only because of
// that build tag, the exact same bounded cleanup-hold rendezvous) as
// the real dedicated launch parent, without that rendezvous existing
// in the module's own binary or its own test binary at all. main never
// runs when re-exec'd with the launch-parent argument: procs' own
// init() already calls os.Exit before main is reached.
package main

import (
	_ "github.com/onrise-factory/runtime/internal/procs"
)

func main() {}
