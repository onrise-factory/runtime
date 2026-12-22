package engine

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// tryExecutorLock is nonblocking. Lock files remain on disk because removing
// one could let two processes lock different inodes for the same executor.
func tryExecutorLock(home, id string) (*os.File, bool, error) {
	name := fmt.Sprintf("%x.lock", sha256.Sum256([]byte(id)))
	dir := filepath.Join(home, "executor-locks")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, false, err
	}
	f, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_RDWR, 0o600) //nolint:gosec // name is the SHA-256 digest of the executor ID
	if err != nil {
		return nil, false, err
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = f.Close()
		if err == unix.EWOULDBLOCK || err == unix.EAGAIN {
			return nil, false, nil
		}
		return nil, false, err
	}
	return f, true, nil
}

func unlockExecutor(f *os.File) error {
	if f == nil {
		return nil
	}
	return f.Close()
}
