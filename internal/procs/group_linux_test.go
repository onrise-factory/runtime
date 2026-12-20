//go:build linux

package procs

import (
	"fmt"
	"os"
	"strings"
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

// TestGroupIsEmptyAfterKill_ZombieOnlyGroupCountsAsEmpty proves that the
// post-SIGKILL check's result for a zombie-only group tracks
// procListingIsComplete exactly: true (the scan runs and finds only a
// zombie) when the listing can be trusted, false (falls back to the
// strict check, which never treats a zombie as gone) when it can't.
// This holds either way the runner's /proc happens to be mounted, so the
// test passes whether or not a restrictive hidepid or subset=pid option
// is in effect.
func TestGroupIsEmptyAfterKill_ZombieOnlyGroupCountsAsEmpty(t *testing.T) {
	pgid, reap := startZombieProcess(t)
	defer reap()

	got := groupIsEmptyAfterKill(pgid)
	want := procListingIsComplete()
	if got != want {
		t.Errorf("groupIsEmptyAfterKill(%d) = %v, want %v (procListingIsComplete())", pgid, got, want)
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

// TestMountinfoProcListingComplete proves mountinfoProcListingComplete's
// decision over a full mountinfo body, not just one line: a single
// unrestricted /proc record is complete, a single restrictive one is
// not, and -- the case stacked mounts make possible -- an unrestricted
// /proc record alongside a restrictive one is not complete regardless
// of which one comes first, since mountinfo's content alone does not
// say which stacked record is in effect.
func TestMountinfoProcListingComplete(t *testing.T) {
	const unrestrictedProc = "25 24 0:22 / /proc rw,relatime shared:12 - proc proc rw"
	const restrictiveProc = "30 25 0:23 / /proc rw,relatime shared:13 - proc proc rw,hidepid=2"
	const nonProcMount = "22 25 8:1 / / rw,relatime shared:1 - ext4 /dev/sda1 rw"

	cases := []struct {
		name  string
		lines []string
		want  bool
	}{
		{
			name:  "single unrestricted /proc record",
			lines: []string{nonProcMount, unrestrictedProc},
			want:  true,
		},
		{
			name:  "single restrictive /proc record",
			lines: []string{nonProcMount, restrictiveProc},
			want:  false,
		},
		{
			name:  "unrestricted record followed by a restrictive one",
			lines: []string{unrestrictedProc, restrictiveProc},
			want:  false,
		},
		{
			name:  "restrictive record followed by an unrestricted one",
			lines: []string{restrictiveProc, unrestrictedProc},
			want:  false,
		},
		{
			name:  "no /proc record at all",
			lines: []string{nonProcMount},
			want:  false,
		},
		{
			name:  "empty mountinfo",
			lines: nil,
			want:  false,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			mountinfo := strings.Join(c.lines, "\n")
			if got := mountinfoProcListingComplete(mountinfo); got != c.want {
				t.Errorf("mountinfoProcListingComplete(%q) = %v, want %v", mountinfo, got, c.want)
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
