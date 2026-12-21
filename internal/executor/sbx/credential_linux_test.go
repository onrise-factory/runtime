//go:build linux

package sbx

import (
	"errors"
	"testing"

	"golang.org/x/sys/unix"
)

func watchCredential(t *testing.T, path string) func() {
	t.Helper()
	fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := unix.Close(fd); err != nil {
			t.Error(err)
		}
	})
	if _, err := unix.InotifyAddWatch(fd, path, unix.IN_OPEN|unix.IN_ACCESS); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		buf := make([]byte, 4096)
		for {
			n, err := unix.Read(fd, buf)
			if n > 0 {
				t.Fatalf("runtime opened or accessed forwarded credential file: %d inotify bytes", n)
			}
			if errors.Is(err, unix.EAGAIN) {
				return
			}
			if err != nil {
				t.Fatalf("read credential watch: %v", err)
			}
		}
	}
}
