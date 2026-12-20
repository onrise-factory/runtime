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

// TestGroupIsEmptyAfterKill_ZombieOnlyGroupCountsAsEmpty proves that, on
// Linux, the post-SIGKILL check still treats a zombie-only group as
// empty -- the whole point of the zombie-aware scan -- in the ordinary
// case this test environment is assumed to run in: /proc listed without
// a restrictive hidepid or subset=pid option, so procListingComplete is
// true and the scan actually runs instead of falling back to strict.
func TestGroupIsEmptyAfterKill_ZombieOnlyGroupCountsAsEmpty(t *testing.T) {
	pgid, reap := startZombieProcess(t)
	defer reap()

	if !groupIsEmptyAfterKill(pgid) {
		t.Errorf("groupIsEmptyAfterKill(%d) = false, want true for a zombie-only group", pgid)
	}
}

// TestParseMountinfoLine proves parseMountinfoLine extracts the mount
// point and filesystem-specific super options from a real mountinfo
// line, and rejects a line with no "-" separator (too short or
// malformed to trust).
func TestParseMountinfoLine(t *testing.T) {
	cases := []struct {
		name         string
		line         string
		wantMount    string
		wantSuperOpt string
		wantOK       bool
	}{
		{
			name:         "ordinary proc mount",
			line:         "25 24 0:22 / /proc rw,nosuid,nodev,noexec,relatime shared:12 - proc proc rw",
			wantMount:    "/proc",
			wantSuperOpt: "rw",
			wantOK:       true,
		},
		{
			name:         "proc mount with hidepid and gid super options",
			line:         "25 24 0:22 / /proc rw,nosuid,nodev,noexec,relatime shared:12 - proc proc rw,hidepid=2,gid=0",
			wantMount:    "/proc",
			wantSuperOpt: "rw,hidepid=2,gid=0",
			wantOK:       true,
		},
		{
			name:         "no optional fields before the separator",
			line:         "25 24 0:22 / /proc rw,relatime - proc proc rw,hidepid=1",
			wantMount:    "/proc",
			wantSuperOpt: "rw,hidepid=1",
			wantOK:       true,
		},
		{
			name:         "unrelated ext4 root mount",
			line:         "22 25 8:1 / / rw,relatime shared:1 - ext4 /dev/sda1 rw",
			wantMount:    "/",
			wantSuperOpt: "rw",
			wantOK:       true,
		},
		{
			name:   "no separator field at all",
			line:   "25 24 0:22 / /proc rw,relatime shared:12",
			wantOK: false,
		},
		{
			name:   "empty line",
			line:   "",
			wantOK: false,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			mountPoint, superOpts, ok := parseMountinfoLine(c.line)
			if ok != c.wantOK {
				t.Fatalf("parseMountinfoLine(%q) ok = %v, want %v", c.line, ok, c.wantOK)
			}
			if !ok {
				return
			}
			if mountPoint != c.wantMount {
				t.Errorf("parseMountinfoLine(%q) mountPoint = %q, want %q", c.line, mountPoint, c.wantMount)
			}
			if superOpts != c.wantSuperOpt {
				t.Errorf("parseMountinfoLine(%q) superOpts = %q, want %q", c.line, superOpts, c.wantSuperOpt)
			}
		})
	}
}

// TestProcSuperOptsRestrictVisibility proves the classification used to
// decide whether /proc's listing can be trusted: hidepid values other
// than 0/off, and subset=pid, are restrictive; hidepid=0, hidepid=off,
// and ordinary options with no hidepid or subset at all are not.
func TestProcSuperOptsRestrictVisibility(t *testing.T) {
	restrictive := []string{
		"rw,hidepid=2,gid=0",
		"rw,hidepid=1",
		"rw,hidepid=invisible",
		"rw,hidepid=noaccess",
		"rw,hidepid=ptraceable",
		"rw,subset=pid",
		"rw,hidepid=2,subset=pid",
	}
	for _, opts := range restrictive {
		if !procSuperOptsRestrictVisibility(opts) {
			t.Errorf("procSuperOptsRestrictVisibility(%q) = false, want true", opts)
		}
	}

	notRestrictive := []string{
		"rw",
		"rw,hidepid=0",
		"rw,hidepid=off",
		"rw,nosuid,nodev,noexec,relatime",
	}
	for _, opts := range notRestrictive {
		if procSuperOptsRestrictVisibility(opts) {
			t.Errorf("procSuperOptsRestrictVisibility(%q) = true, want false", opts)
		}
	}
}
