// Command fakeagent stands in for a real agent CLI during recovery-harness
// runs. See spike/fakeagent/agentmain for the behavior; this is a thin
// wrapper so fakeagent also builds and runs as its own standalone binary
// (AC4), even though spike/cmd/recovery plays the same role itself,
// in-process, via argv0 dispatch, without needing this binary built.
package main

import (
	"os"

	"github.com/onrise-factory/runtime/spike/fakeagent/agentmain"
)

func main() {
	os.Exit(agentmain.Run(os.Args[1:], os.Stdout))
}
