//go:build unix

package file

import (
	"os"
	"syscall"
)

// defaultOwnerCheckFromFile reads the owning uid from f's already-open
// file descriptor on linux and darwin, the two platforms this runtime
// targets (see internal/procs).
func defaultOwnerCheckFromFile(f *os.File) (int, bool, error) {
	info, err := f.Stat()
	if err != nil {
		return 0, false, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false, nil
	}
	return int(stat.Uid), true, nil
}
