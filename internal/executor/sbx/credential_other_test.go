//go:build !linux

package sbx

import "testing"

func TestRunStreamsAndForwardsCredentials(t *testing.T) {
	t.Skip("credential file-open observation requires Linux inotify")
}
