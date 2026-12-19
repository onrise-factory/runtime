package harness

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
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

// CheckI1 verifies that no marker appears on more than one GitHub comment,
// and no branch has more than one pull request.
func CheckI1(log *ghlog.Log) (ok bool, detail string) {
	comments, err := log.Comments()
	if err != nil {
		return false, fmt.Sprintf("reading comments: %v", err)
	}
	seenMarker := map[string]string{} // marker -> first comment ID
	for _, c := range comments {
		if c.Marker == "" {
			continue
		}
		if firstID, dup := seenMarker[c.Marker]; dup {
			return false, fmt.Sprintf("marker %q appears on more than one comment: %s and %s", c.Marker, firstID, c.ID)
		}
		seenMarker[c.Marker] = c.ID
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

// CheckI2 verifies that the worktree at worktreeDir is at its recorded base
// commit, at its recorded result commit, or that needsReconcile is true
// (the run is needs_reconcile, in which case any worktree state is
// allowed).
func CheckI2(worktreeDir, baseCommit, resultCommit string, needsReconcile bool) (ok bool, detail string) {
	if needsReconcile {
		return true, ""
	}

	cmd := exec.Command("git", "-C", worktreeDir, "rev-parse", "HEAD") //nolint:gosec // worktreeDir is a harness-controlled path, never external input
	out, err := cmd.Output()
	if err != nil {
		return false, fmt.Sprintf("reading HEAD of %s: %v", worktreeDir, err)
	}
	actual := strings.TrimSpace(string(out))

	if actual == baseCommit || actual == resultCommit {
		return true, ""
	}
	return false, fmt.Sprintf("worktree %s is at %s, want base commit %s or result commit %s", worktreeDir, actual, baseCommit, resultCommit)
}

// CheckI3 verifies that no approver is counted more than once for the same
// gate and attempt.
func CheckI3(log *ghlog.Log) (ok bool, detail string) {
	approvals, err := log.Approvals()
	if err != nil {
		return false, fmt.Sprintf("reading approvals: %v", err)
	}
	seen := map[string]bool{}
	for _, a := range approvals {
		key := a.Gate + "/" + a.Attempt + "/" + a.Approver
		if seen[key] {
			return false, fmt.Sprintf("approver %q counted more than once for gate %q attempt %q", a.Approver, a.Gate, a.Attempt)
		}
		seen[key] = true
	}
	return true, ""
}

// CheckI4 verifies that within 30 seconds of restart, the run is
// progressing again or is in a state the runtime is allowed to stop in. A
// status that has not yet recovered is only a violation once more than 30
// seconds have elapsed; before that it is still within the grace window.
func CheckI4(elapsed time.Duration, status string) (ok bool, detail string) {
	if recoveredStatuses[status] {
		return true, ""
	}
	if elapsed <= 30*time.Second {
		return true, ""
	}
	return false, fmt.Sprintf("status %q had not recovered after %s (> 30s) since restart", status, elapsed)
}

type procEntry struct {
	PID int `json:"pid"`
}

// CheckI5 verifies that no process named in the procs.json file at
// procsPath is still alive.
func CheckI5(procsPath string) (ok bool, detail string) {
	data, err := os.ReadFile(procsPath) //nolint:gosec // procsPath is a harness-controlled path under ONRISE_HOME, never external input
	if err != nil {
		return false, fmt.Sprintf("reading %s: %v", procsPath, err)
	}
	var entries []procEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		return false, fmt.Sprintf("parsing %s: %v", procsPath, err)
	}

	for _, e := range entries {
		if processAlive(e.PID) {
			return false, fmt.Sprintf("process %d from an earlier attempt is still alive", e.PID)
		}
	}
	return true, ""
}

// processAlive reports whether pid names a running process, using signal 0
// (sends no actual signal) on both Linux and macOS.
func processAlive(pid int) bool {
	return syscall.Kill(pid, 0) == nil
}
