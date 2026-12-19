// Command fakegithub is a fake GitHub server: an HTTP process that records
// every comment, pull request and approval it receives to an on-disk log
// (internal/testkit/fakegithub/ghlog) before responding 200, so the log is intact even
// if the server itself is killed and restarted against the same -log path.
//
// It behaves like real GitHub in one important way: it has no notion of a
// hidden marker or of "duplicate" anything. It stores whatever it is given.
// Detecting a duplicate marker or a branch with more than one pull request
// is harness.CheckI1's job, reading the log afterward — not this server's.
//
// See internal/testkit/fakegithub for the behavior; this is a thin wrapper
// so it builds and runs as its own binary.
package main

import (
	"os"

	"github.com/onrise-factory/runtime/internal/testkit/fakegithub"
)

func main() {
	os.Exit(fakegithub.Run(os.Args[1:], os.Stdout, os.Stderr))
}
