//go:build !linux && !darwin

package doctor

import (
	"io"
	"os"
)

// openRegularPidFile is a plain, bounded read behind this build tag:
// this platform gets no O_NONBLOCK/O_NOFOLLOW equivalent here, the
// same accepted gap as process-group tree-killing not applying to it
// either. ok is always true after a successful open.
func openRegularPidFile(path string) (data []byte, ok bool, err error) {
	f, err := os.Open(path) //nolint:gosec // path is built from a resolved ONRISE_HOME, not external input
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = f.Close() }()

	data, err = io.ReadAll(io.LimitReader(f, maxPidFileBytes))
	return data, true, err
}
