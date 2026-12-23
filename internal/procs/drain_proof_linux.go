//go:build linux

package procs

import (
	"net"

	"github.com/onrise-factory/runtime/internal/drainpeer"
	"github.com/onrise-factory/runtime/internal/ownership"
)

// drainProofFullCoverage is true on Linux: nil-CleanupErr already folds
// in reapAdoptedDescendants. A test may flip this to exercise Darwin's
// fail-closed path.
var drainProofFullCoverage = true

// openDrainProofListener binds to Linux's abstract AF_UNIX namespace,
// sidestepping sun_path's 108-byte limit and needing no filesystem
// cleanup -- there is no inode. The address comes from drainpeer.DialAddr,
// not computed locally, so this listener and ownership.FenceDrained's own
// dial (and RequestDrainProof's) can never disagree about where it is.
func openDrainProofListener(fencedDir string, permit ownership.Record) (net.Listener, func(), error) {
	addr := drainpeer.DialAddr(fencedDir, permit.Generation, permit.Nonce, permit.HelperPID, permit.HelperStart)
	ln, err := net.Listen("unix", addr)
	if err != nil {
		return nil, nil, err
	}
	return ln, func() { _ = ln.Close() }, nil
}
