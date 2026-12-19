package harness

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/onrise-factory/runtime/spike/fakegithub/ghlog"
)

// recoveredStatuses are the run states I4 treats as recovered: progressing
// again (running, waiting_approval), or a state the runtime is allowed to
// stop in (needs_reconcile, blocked, or terminal). "queued" is deliberately
// excluded: a run stuck queued has not yet progressed or stopped (see
// docs/MVP/tasks.md "Run states").
var recoveredStatuses = map[string]bool{
	"running":          true,
	"waiting_approval": true,
	"needs_reconcile":  true,
	"blocked":          true,
	"succeeded":        true,
	"failed":           true,
	"cancelled":        true,
}

// markerPattern matches the hidden-marker convention embedded in a comment
// body: an HTML comment of the form "<!-- marker:VALUE -->". Real GitHub
// has no notion of this; it is purely an application-level convention a
// poster embeds in the comment text it sends.
var markerPattern = regexp.MustCompile(`<!--\s*marker:(\S+?)\s*-->`)

// ExtractMarker returns the hidden marker embedded in body, or "" if body
// carries none.
func ExtractMarker(body string) string {
	m := markerPattern.FindStringSubmatch(body)
	if m == nil {
		return ""
	}
	return m[1]
}

// CheckI1 verifies that no marker appears on more than one GitHub comment,
// and no branch has more than one pull request. The marker is parsed from
// each comment's body (see ExtractMarker); the fake GitHub server itself
// stores whatever it is given and does not deduplicate.
func CheckI1(log *ghlog.Log) (ok bool, detail string) {
	comments, err := log.Comments()
	if err != nil {
		return false, fmt.Sprintf("reading comments: %v", err)
	}
	seenMarker := map[string]string{} // marker -> first comment ID
	for _, c := range comments {
		m := ExtractMarker(c.Body)
		if m == "" {
			continue
		}
		if firstID, dup := seenMarker[m]; dup {
			return false, fmt.Sprintf("marker %q appears on more than one comment: %s and %s", m, firstID, c.ID)
		}
		seenMarker[m] = c.ID
	}

	prs, err := log.PullRequests()
	if err != nil {
		return false, fmt.Sprintf("reading pull requests: %v", err)
	}
	seenBranch := map[string]string{} // branch -> first PR ID
	for _, pr := range prs {
		if pr.Branch == "" {
			continue
		}
		if firstID, dup := seenBranch[pr.Branch]; dup {
			return false, fmt.Sprintf("branch %q has more than one pull request: %s and %s", pr.Branch, firstID, pr.ID)
		}
		seenBranch[pr.Branch] = pr.ID
	}

	return true, ""
}

// CheckI2 verifies that the worktree at worktreeDir is clean (no
// uncommitted changes) and at its recorded base commit or its recorded
// result commit, or that needsReconcile is true (the run is
// needs_reconcile, in which case any worktree state is allowed).
func CheckI2(worktreeDir, baseCommit, resultCommit string, needsReconcile bool) (ok bool, detail string) {
	if needsReconcile {
		return true, ""
	}

	statusCmd := exec.Command("git", "-C", worktreeDir, "status", "--porcelain") //nolint:gosec // worktreeDir is a harness-controlled path, never external input
	statusOut, err := statusCmd.Output()
	if err != nil {
		return false, fmt.Sprintf("reading git status of %s: %v", worktreeDir, err)
	}
	if strings.TrimSpace(string(statusOut)) != "" {
		return false, fmt.Sprintf("worktree %s is not clean: %s", worktreeDir, strings.TrimSpace(string(statusOut)))
	}

	headCmd := exec.Command("git", "-C", worktreeDir, "rev-parse", "HEAD") //nolint:gosec // worktreeDir is a harness-controlled path, never external input
	headOut, err := headCmd.Output()
	if err != nil {
		return false, fmt.Sprintf("reading HEAD of %s: %v", worktreeDir, err)
	}
	actual := strings.TrimSpace(string(headOut))

	if actual == baseCommit || actual == resultCommit {
		return true, ""
	}
	return false, fmt.Sprintf("worktree %s is at %s, want base commit %s or result commit %s", worktreeDir, actual, baseCommit, resultCommit)
}

// countedApprovalKey identifies one (gate, attempt, approver) triple.
func countedApprovalKey(gate, attempt, approver string) string {
	return gate + "/" + attempt + "/" + approver
}

// CheckI3 verifies that no approver was COUNTED more than once for the same
// gate and attempt, reading countedApprovalsPath: a record the engine
// itself appends to each time it actually applies (counts) a decision. This
// is deliberately not the fake GitHub delivery log — a decision can be
// delivered to an engine more than once (e.g. a retried call) without that
// alone violating I3; what matters is how many times the engine counted
// it.
func CheckI3(countedApprovalsPath string) (ok bool, detail string) {
	data, err := os.ReadFile(countedApprovalsPath) //nolint:gosec // countedApprovalsPath is a harness-controlled path under ONRISE_HOME, never external input
	if err != nil {
		if os.IsNotExist(err) {
			return true, ""
		}
		return false, fmt.Sprintf("reading %s: %v", countedApprovalsPath, err)
	}

	seen := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var rec ghlog.ApprovalRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			return false, fmt.Sprintf("parsing %s: %v", countedApprovalsPath, err)
		}
		key := countedApprovalKey(rec.Gate, rec.Attempt, rec.Approver)
		if seen[key] {
			return false, fmt.Sprintf("approver %q counted more than once for gate %q attempt %q", rec.Approver, rec.Gate, rec.Attempt)
		}
		seen[key] = true
	}
	return true, ""
}

// I4Timeout is the real 30-second recovery window docs/MVP/tasks.md
// requires; callers outside tests pass this to CheckI4.
const I4Timeout = 30 * time.Second

// i4PollInterval bounds how often CheckI4 re-polls while waiting for
// recovery.
const i4PollInterval = 5 * time.Millisecond

// CheckI4 polls poll (typically a run's current status) until it reports a
// recovered status (see recoveredStatuses) or timeout elapses, whichever
// comes first. It does not report success before an actual observation
// shows recovery: a status that is merely within the grace window but not
// yet recovered keeps polling rather than passing early.
func CheckI4(poll func() (status string, err error), timeout time.Duration) (ok bool, detail string) {
	deadline := time.Now().Add(timeout)
	var lastStatus string
	for {
		status, err := poll()
		if err != nil {
			return false, fmt.Sprintf("reading status: %v", err)
		}
		lastStatus = status
		if recoveredStatuses[status] {
			return true, ""
		}
		if time.Now().After(deadline) {
			return false, fmt.Sprintf("status %q had not recovered within %s", lastStatus, timeout)
		}
		time.Sleep(i4PollInterval)
	}
}

type procEntry struct {
	PID int `json:"pid"`
}

// maxProcsFileBytes bounds how much of a procs.json file CheckI5 will read,
// so a corrupt or unexpectedly huge file is rejected instead of read
// unbounded into memory.
const maxProcsFileBytes = 1 << 20 // 1 MiB

// CheckI5 verifies that no process named in the procs.json file at
// procsPath is still alive.
func CheckI5(procsPath string) (ok bool, detail string) {
	info, err := os.Stat(procsPath)
	if err != nil {
		return false, fmt.Sprintf("stat %s: %v", procsPath, err)
	}
	if info.Size() > maxProcsFileBytes {
		return false, fmt.Sprintf("%s is %d bytes, over the %d byte limit", procsPath, info.Size(), int64(maxProcsFileBytes))
	}

	data, err := os.ReadFile(procsPath) //nolint:gosec // procsPath is a harness-controlled path under ONRISE_HOME, size-checked above
	if err != nil {
		return false, fmt.Sprintf("reading %s: %v", procsPath, err)
	}
	var entries []procEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		return false, fmt.Sprintf("parsing %s: %v", procsPath, err)
	}

	for _, e := range entries {
		if ProcessAlive(e.PID) {
			return false, fmt.Sprintf("process %d from an earlier attempt is still alive", e.PID)
		}
	}
	return true, ""
}

// ProcessAlive reports whether pid names a process that is genuinely still
// running — as opposed to gone entirely, or a zombie awaiting reap by its
// parent, which this treats as already terminated: a zombie consumes no
// resources and can take no further action, so it is not "alive" in the
// sense I5 cares about.
func ProcessAlive(pid int) bool {
	if syscall.Kill(pid, 0) != nil {
		return false
	}
	return !isZombie(pid)
}

// isZombie reports whether pid is a zombie process. On Linux it reads
// /proc/<pid>/stat; elsewhere it shells out to the standard `ps` utility
// (present on macOS and other Unixes by default, so this stays
// stdlib-only: no new go.mod dependency).
func isZombie(pid int) bool {
	if data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid)); err == nil { //nolint:gosec // pid is a harness-controlled integer, and this path only exists on Linux's /proc
		return statFieldIsZombie(data)
	}

	out, err := exec.Command("ps", "-o", "state=", "-p", fmt.Sprintf("%d", pid)).Output() //nolint:gosec // pid is a harness-controlled integer, not external input
	if err != nil {
		return false
	}
	state := strings.TrimSpace(string(out))
	return strings.HasPrefix(state, "Z")
}

// statFieldIsZombie parses the third whitespace-separated field of a
// /proc/<pid>/stat line (the state character), accounting for the
// executable-name field possibly containing spaces inside parentheses.
func statFieldIsZombie(stat []byte) bool {
	s := string(stat)
	close := strings.LastIndex(s, ")")
	if close < 0 || close+2 > len(s) {
		return false
	}
	rest := strings.TrimSpace(s[close+1:])
	fields := strings.SplitN(rest, " ", 2)
	if len(fields) == 0 {
		return false
	}
	return fields[0] == "Z"
}
