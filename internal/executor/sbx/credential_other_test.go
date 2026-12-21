//go:build !linux

package sbx

import "testing"

func watchCredential(t *testing.T, _ string) func() {
	t.Helper()
	t.Skip("credential file-open observation requires Linux inotify")
	return func() {}
}
