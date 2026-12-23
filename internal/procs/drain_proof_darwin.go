//go:build darwin

package procs

import (
	"net"
	"os"

	"github.com/onrise-factory/runtime/internal/drainpeer"
	"github.com/onrise-factory/runtime/internal/ownership"
)

// drainProofFullCoverage is false on Darwin: no subreaper equivalent, so
// a nil CleanupErr proves only the signalled group. See
// drainProofServer.handle.
var drainProofFullCoverage = false

// openDrainProofListener binds inside the attempt's own directory, since
// Darwin has no abstract AF_UNIX namespace. The path comes from
// drainpeer.DialAddr, not computed locally, so this listener and
// ownership.FenceDrained's own dial (and RequestDrainProof's) can never
// disagree about where it is. A path exceeding sun_path (104 bytes) fails
// net.Listen; startDrainProofServer treats that as a non-fatal no-op, the
// same pinned limitation adoption already has here.
func openDrainProofListener(fencedDir string, permit ownership.Record) (net.Listener, func(), error) {
	path := drainpeer.DialAddr(fencedDir, permit.Generation, permit.Nonce, permit.HelperPID, permit.HelperStart)
	_ = os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, nil, err
	}
	_ = os.Chmod(path, 0o600)
	return ln, func() { _ = ln.Close(); _ = os.Remove(path) }, nil
}
