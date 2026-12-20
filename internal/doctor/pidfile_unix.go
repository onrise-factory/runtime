//go:build linux || darwin

package doctor

import (
	"io"
	"os"
	"syscall"
)

// openRegularPidFile opens path for reading without the race a
// separate Lstat-then-Open by path would have (the file at path could
// change between the two calls): O_NONBLOCK makes the open itself
// return immediately even for a FIFO with no writer, rather than
// blocking there, and O_NOFOLLOW refuses a symlink outright rather
// than opening whatever it points to. Once open, an Fstat on the
// resulting fd — not a second, separately racy stat by path — decides
// whether it names a regular file; ok is false, with a nil error, for
// anything else, so the caller never reads from it.
func openRegularPidFile(path string) (data []byte, ok bool, err error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0) //nolint:gosec // path is built from a resolved ONRISE_HOME, not external input
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return nil, false, err
	}
	if !info.Mode().IsRegular() {
		return nil, false, nil
	}

	data, err = io.ReadAll(io.LimitReader(f, maxPidFileBytes))
	return data, true, err
}
