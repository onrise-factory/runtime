//go:build linux

package procs

import (
	"fmt"
	"os"
	"syscall"
	"testing"
)

// TestStatErrMeansGone_OnlyNotExistCountsAsGone proves statErrMeansGone's
// classification: a not-exist error (the only way groupMembersAllZombieOrGone
// may treat a pid as "gone") returns true, while every other kind of read
// failure -- permission denied, a parse failure, or anything else -- returns
// false, so the scan treats that pid conservatively as a possibly-still-live
// member instead of silently skipping it.
func TestStatErrMeansGone_OnlyNotExistCountsAsGone(t *testing.T) {
	notExist := &os.PathError{Op: "open", Path: "/proc/999999/stat", Err: syscall.ENOENT}
	if !statErrMeansGone(notExist) {
		t.Errorf("statErrMeansGone(%v) = false, want true for a not-exist error", notExist)
	}
	if !statErrMeansGone(syscall.ESRCH) {
		t.Error("statErrMeansGone(ESRCH) = false, want true")
	}

	permissionDenied := &os.PathError{Op: "open", Path: "/proc/1/stat", Err: syscall.EACCES}
	if statErrMeansGone(permissionDenied) {
		t.Errorf("statErrMeansGone(%v) = true, want false for a permission error", permissionDenied)
	}
	parseFailure := fmt.Errorf("procs: unexpected /proc/1/stat format")
	if statErrMeansGone(parseFailure) {
		t.Errorf("statErrMeansGone(%v) = true, want false for a parse failure", parseFailure)
	}
}
