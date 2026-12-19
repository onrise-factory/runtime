// Command fakeagent stands in for a real agent CLI during recovery-harness
// runs and end-to-end tests. See internal/testkit/fakeagent for the
// behavior; this is a thin wrapper so it builds as its own binary.
package main

import (
	"os"

	"github.com/onrise-factory/runtime/internal/testkit/fakeagent"
)

func main() {
	os.Exit(fakeagent.Run(os.Args[1:], os.Stdout))
}
