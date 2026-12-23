package harness

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/onrise-factory/runtime/internal/procs"
	"github.com/onrise-factory/runtime/internal/testkit/fakegithub/ghlog"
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

// markerPattern matches the hidden-marker convention docs/MVP/tasks.md
// "Reconciling external effects" rule 4 specifies: an HTML comment of the
// form "<!-- onrise:run/step/attempt -->". Real GitHub has no notion of
// this; it is purely an application-level convention a poster embeds in
// the comment text it sends.
var markerPattern = regexp.MustCompile(`<!--\s*onrise:(\S+?)\s*-->`)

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

// CountedApproval is one gate+attempt+approver an Engine has actually
// applied (counted), as opposed to merely received.
type CountedApproval struct {
	Gate     string `json:"gate"`
	Attempt  string `json:"attempt"`
	Approver string `json:"approver"`
}

// validHome rejects an empty or non-absolute home. Every function below
// that takes a home resolves a state file relative to it (via
// filepath.Join); filepath.Join("", "commits.json") is simply
// "commits.json", a path relative to whatever the caller's current
// working directory happens to be, not an error -- so a caller that
// forgets to set up a home, or passes a relative one by mistake, would
// otherwise read or write state scattered across the working directory
// instead of failing loudly.
func validHome(home string) error {
	if home == "" {
		return fmt.Errorf("home must not be empty")
	}
	if !filepath.IsAbs(home) {
		return fmt.Errorf("home must be an absolute path, got %q", home)
	}
	return nil
}

// CountedApprovalsPath returns the path, under home (an iteration's
// Env.Home), to the file every Engine implementation must append one
// CountedApproval line to, via RecordApprovalCounted, each time it
// actually counts an approval decision. This is part of the Engine
// contract (see Engine.Approve's godoc), engine-neutral so CheckI3 holds
// regardless of which Engine produced the state: it is deliberately not
// the fake GitHub transport log, since a decision can be delivered to an
// engine more than once (e.g. a retried call) without that alone
// violating I3 -- what matters is how many times the engine counted it.
func CountedApprovalsPath(home string) string {
	return filepath.Join(home, "counted_approvals.jsonl")
}

func countedApprovalKey(gate, attempt, approver string) string {
	return gate + "/" + attempt + "/" + approver
}

// RecordApprovalCounted appends d's gate, attempt and approver to home's
// counted-approvals file (CountedApprovalsPath). An Engine calls this
// exactly once per decision it actually applies.
func RecordApprovalCounted(home string, d ApprovalDecision) error {
	if err := validHome(home); err != nil {
		return err
	}
	path := CountedApprovalsPath(home)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600) //nolint:gosec // home is a harness-controlled ONRISE_HOME-shaped directory, never external input
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	b, err := json.Marshal(CountedApproval{Gate: d.Gate, Attempt: d.Attempt, Approver: d.Approver})
	if err != nil {
		return err
	}
	_, err = f.Write(append(b, '\n'))
	return err
}

// ApprovalCounted reports whether gate+attempt+approver already has a
// recorded count under home.
func ApprovalCounted(home, gate, attempt, approver string) (bool, error) {
	if err := validHome(home); err != nil {
		return false, err
	}
	data, err := os.ReadFile(CountedApprovalsPath(home)) //nolint:gosec // home is a harness-controlled ONRISE_HOME-shaped directory, never external input
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	want := countedApprovalKey(gate, attempt, approver)
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var rec CountedApproval
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			return false, err
		}
		if countedApprovalKey(rec.Gate, rec.Attempt, rec.Approver) == want {
			return true, nil
		}
	}
	return false, nil
}

// CheckI3 verifies that no approver was counted more than once for the
// same gate and attempt, reading home's engine-neutral counted-approvals
// record (CountedApprovalsPath). I3 only forbids counting more than once:
// a missing or empty record -- no approval was ever counted for this
// iteration -- is not itself a violation, even if a decision was
// delivered; an engine that never counts a delivered decision has a
// liveness problem outside I3's rule, not a safety one.
func CheckI3(home string) (ok bool, detail string) {
	if err := validHome(home); err != nil {
		return false, err.Error()
	}
	data, err := os.ReadFile(CountedApprovalsPath(home)) //nolint:gosec // home is a harness-controlled ONRISE_HOME-shaped directory, never external input
	if err != nil {
		if os.IsNotExist(err) {
			return true, ""
		}
		return false, fmt.Sprintf("reading %s: %v", CountedApprovalsPath(home), err)
	}

	seen := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var rec CountedApproval
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			return false, fmt.Sprintf("parsing %s: %v", CountedApprovalsPath(home), err)
		}
		key := countedApprovalKey(rec.Gate, rec.Attempt, rec.Approver)
		if seen[key] {
			return false, fmt.Sprintf("approver %q counted more than once for gate %q attempt %q", rec.Approver, rec.Gate, rec.Attempt)
		}
		seen[key] = true
	}
	return true, ""
}

// commitPair is the on-disk shape every Engine implementation writes to
// CommitsPath (e.g. spike/harness/stub's identically-shaped commitsPath),
// so the orchestrator can read base/result commits for CheckI2 without
// importing any specific Engine's package.
type commitPair struct {
	Base   string `json:"base"`
	Result string `json:"result"`
}

// CommitsPath returns the path, under home (an iteration's Env.Home), to
// the file every Engine implementation records its base and result
// commits to, for CheckI2 — engine-neutral, mirroring CountedApprovalsPath.
func CommitsPath(home string) string {
	return filepath.Join(home, "commits.json")
}

// RecordCommits writes base and result (result may be "" if not yet
// known) to CommitsPath(home). Provided for tests and for an orchestrator
// driving a run directly in-process; a subprocess-based Engine normally
// writes this file itself.
func RecordCommits(home, base, result string) error {
	if err := validHome(home); err != nil {
		return err
	}
	b, err := json.Marshal(commitPair{Base: base, Result: result})
	if err != nil {
		return err
	}
	return os.WriteFile(CommitsPath(home), b, 0o600) //nolint:gosec // home is a harness-controlled ONRISE_HOME-shaped directory, never external input
}

// LoadCommits returns the base/result commits recorded under home
// (CommitsPath), engine-neutral so the orchestrator can call CheckI2
// regardless of which Engine produced the state. Result is "" if only the
// base commit has been recorded so far.
func LoadCommits(home string) (base, result string, err error) {
	if err := validHome(home); err != nil {
		return "", "", err
	}
	data, err := os.ReadFile(CommitsPath(home)) //nolint:gosec // home is a harness-controlled ONRISE_HOME-shaped directory, never external input
	if err != nil {
		return "", "", err
	}
	var c commitPair
	if err := json.Unmarshal(data, &c); err != nil {
		return "", "", err
	}
	return c.Base, c.Result, nil
}

// ProcsPath returns the path, under home, to the file CheckI5 reads —
// engine-neutral, mirroring CommitsPath and CountedApprovalsPath.
func ProcsPath(home string) string {
	return filepath.Join(home, "procs.json")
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
	PID  int    `json:"pid"`
	Role string `json:"role"`
	// StartTime is the process's internal/procs.Identity.StartTime,
	// recorded by the Engine at the moment it started the process (via
	// internal/procs.DefaultLookup). It is the only thing that lets
	// KillLeftoverProcesses tell a genuine leftover from an unrelated
	// process the OS has since handed this same numeric PID to: zero
	// means the record predates start-time tracking or is otherwise
	// malformed, and is never trusted enough to signal (see
	// verifyLeftover).
	StartTime int64 `json:"start_time,omitempty"`
}

// classifyRole reduces procEntry's Role field -- read back from a JSON
// file on disk, so never trusted to hold only what this package's own
// writers put there -- to one of a fixed, known set before it is used
// for anything beyond the "agent" comparison CheckI5 already does: a
// corrupt procs.json, a future writer's typo, or bytes deliberately
// shaped like a path or containing control characters must never flow,
// verbatim, into a diagnostic message (see wrapKillErr's callers in
// KillLeftoverProcesses). Every real writer (spike/dbos/agent.go,
// spike/sqlitesm/agent.go, spike/harness/stub/engine.go) only ever
// writes "agent"; anything else classifies to "unknown".
func classifyRole(role string) string {
	if role == "agent" {
		return "agent"
	}
	return "unknown"
}

// maxProcsFileBytes bounds how much of a procs.json file CheckI5 will read,
// so a corrupt or unexpectedly huge file is rejected instead of read
// unbounded into memory.
const maxProcsFileBytes = 1 << 20 // 1 MiB

// CheckI5 verifies that no process named in the procs.json file at
// procsPath is still alive. A missing file is not a violation: it means no
// process was ever recorded as started for this iteration, which is
// vacuously compliant, not a failure to clean one up.
func CheckI5(procsPath string) (ok bool, detail string) {
	f, err := os.Open(procsPath) //nolint:gosec // procsPath is a harness-controlled path under ONRISE_HOME, never external input
	if err != nil {
		if os.IsNotExist(err) {
			return true, ""
		}
		return false, fmt.Sprintf("opening %s: %v", procsPath, err)
	}
	defer func() { _ = f.Close() }()

	// A single open plus a bounded reader, rather than a separate Stat
	// followed by an unrestricted ReadFile, so the bound holds even
	// against a file still being written concurrently.
	data, err := io.ReadAll(io.LimitReader(f, maxProcsFileBytes+1))
	if err != nil {
		return false, fmt.Sprintf("reading %s: %v", procsPath, err)
	}
	if len(data) > maxProcsFileBytes {
		return false, fmt.Sprintf("%s is over the %d byte limit", procsPath, int64(maxProcsFileBytes))
	}
	var entries []procEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		return false, fmt.Sprintf("parsing %s: %v", procsPath, err)
	}

	for _, e := range entries {
		if e.Role == "agent" {
			// e.PID is a process-group leader's PID (see
			// spike/harness/stub's killGroup): the leader can have
			// already exited while a child it spawned, sharing the same
			// group, is still running, so the group -- not just this one
			// PID -- is what must be checked.
			if ProcessGroupAlive(e.PID) {
				return false, fmt.Sprintf("process group %d from an earlier attempt is still alive", e.PID)
			}
			continue
		}
		if ProcessAlive(e.PID) {
			return false, fmt.Sprintf("process %d from an earlier attempt is still alive", e.PID)
		}
	}
	return true, ""
}

// KillProcessGroupUntilDead stops a just-started group while its leader's
// start-time identity remains verifiable. It checks the leader before
// every signal and accepts absence only after the leader has exited and
// a fresh group scan sees no live members. A surviving group with no
// verifiable leader requires individually recorded child identities.
func KillProcessGroupUntilDead(pgid int, timeout time.Duration) error {
	if err := unsafePID(pgid); err != nil {
		return err
	}
	first, err := procs.DefaultLookup(pgid)
	if errors.Is(err, procs.ErrProcessNotFound) {
		alive, probeErr := processGroupLiveness(pgid)
		if probeErr == nil && !alive {
			return nil
		}
		return fmt.Errorf("group %d has live or unknown members but no verifiable leader", pgid)
	}
	if err != nil {
		return err
	}
	if first.StartTime <= 0 || first.GroupID != pgid {
		return fmt.Errorf("group %d has no valid leader identity", pgid)
	}
	deadline := time.Now().Add(timeout)
	// signaled becomes true only when the raw kernel signal call itself
	// found a live member to deliver SIGKILL to -- never merely because
	// the group-kill attempt ended without error, which can also mean
	// ESRCH (kill(-pgid, ...) found no member at all: the group was
	// already fully empty before this call ever touched it) or an EPERM
	// that ResolveGroupSignalError's own fallback just independently
	// confirmed as absent. Neither of those killed anything just now, so
	// neither may authorize observeGroupAbsence's tolerance for a later
	// transient-looking live reading: both return success immediately
	// below instead, since absence was already freshly established right
	// there, and the leader going missing afterward is otherwise exactly
	// the no-verified-signal case above (first's own lookup), which must
	// keep that same one-shot, no-retry, fail-closed-immediately
	// behavior.
	signaled := false
	for {
		leader, lookupErr := procs.DefaultLookup(pgid)
		if errors.Is(lookupErr, procs.ErrProcessNotFound) {
			if !signaled {
				alive, probeErr := processGroupLiveness(pgid)
				if probeErr == nil && !alive {
					return nil
				}
				return fmt.Errorf("group %d has live or unknown members but its leader exited before any signal was sent", pgid)
			}
			return observeGroupAbsence(pgid, deadline)
		}
		if lookupErr != nil {
			return lookupErr
		}
		if leader.StartTime != first.StartTime || leader.GroupID != pgid {
			return fmt.Errorf("group %d leader identity changed during cleanup", pgid)
		}
		rawErr := signalPID(-pgid, syscall.SIGKILL)
		if resolveErr := ResolveGroupSignalError(pgid, rawErr); resolveErr != nil {
			return wrapKillErr(resolveErr, pgid, "group")
		}
		if rawErr != nil {
			// ESRCH, or an EPERM ResolveGroupSignalError's fallback just
			// freshly confirmed as empty: nothing was actually signaled,
			// but absence was already established right there -- no
			// further observation is needed or authorized. Still bound
			// by this call's original deadline: the syscall itself, or
			// the EPERM fallback's own lookup+probe, can run long enough
			// to cross it, and that confirmation must not bypass the
			// deadline just because it happened to arrive late.
			return confirmedEmptyWithinDeadline(pgid, deadline)
		}
		signaled = true
		if time.Now().After(deadline) {
			return fmt.Errorf("process group %d did not fully exit within %s", pgid, timeout)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// observeGroupAbsence is reached only once a signal has actually been sent
// to a verified leader and a later procs.DefaultLookup then reports it
// gone. From here it never signals again, and never looks the leader up
// again either: having lost the one identity that authorized a group-wide
// kill, it has no way to tell a reused pgid's new owner from the original
// leader, so it only polls for confirmed absence -- not a new deadline,
// the cleanup's original one -- and fails closed the instant a reading
// cannot be trusted. A reading is only ever accepted while time.Now() is
// still before deadline: a probe that itself runs long enough to return
// after the deadline has passed must never be treated as success, even
// when it reports the group empty, since by then the deadline's bound on
// how long this call may wait has already been exceeded.
func observeGroupAbsence(pgid int, deadline time.Time) error {
	for {
		alive, probeErr := processGroupLiveness(pgid)
		if probeErr != nil {
			return fmt.Errorf("group %d has unknown members after its verified leader exited: %w", pgid, probeErr)
		}
		if !alive {
			return confirmedEmptyWithinDeadline(pgid, deadline)
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("group %d still had live members after its verified leader exited, and the cleanup deadline passed", pgid)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// confirmedEmptyWithinDeadline reports success for an absence this call
// just confirmed, but only while deadline has not yet passed: resolving
// that confirmation -- a syscall, an EPERM fallback's lookup+probe, or a
// liveness poll -- can itself take long enough to run past the deadline,
// and a confirmation that only arrives after it must be refused exactly
// like any other reading that comes too late, never silently accepted as
// a bypass of the deadline this call was given. Shared by every site in
// this file that accepts a "the group is empty" reading, so one change
// here closes the check everywhere at once.
func confirmedEmptyWithinDeadline(pgid int, deadline time.Time) error {
	if time.Now().Before(deadline) {
		return nil
	}
	return fmt.Errorf("group %d was confirmed empty only after its cleanup deadline had already passed", pgid)
}

// KillLeftoverProcesses reads procsPath and stops only processes with
// verified start-time identities. It targets a group while its leader
// remains verifiable; after leader exit it can stop a separately recorded
// child by its own identity. Unverifiable survivors produce an error.
func KillLeftoverProcesses(procsPath string, timeout time.Duration) error {
	f, err := os.Open(procsPath) //nolint:gosec // procsPath is a harness-controlled path under ONRISE_HOME, never external input
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	data, err := io.ReadAll(io.LimitReader(f, maxProcsFileBytes+1))
	_ = f.Close()
	if err != nil {
		return err
	}
	if len(data) > maxProcsFileBytes {
		// procsPath is interpolated into this message (so the limit can be
		// traced back to the offending file), but that must never be
		// allowed to steer CleanupFailureClass's answer: procsPath is
		// derived from ONRISE_HOME, and a crafted or merely coincidental
		// home directory name could otherwise contain the literal text of
		// one of this file's own other diagnostics (Factory #100 pass 1
		// review). newCleanupCause assigns the class here, at the source,
		// never by matching this formatted message's text afterward.
		return newCleanupCause("evidence", fmt.Sprintf("%s is over the %d byte limit", procsPath, int64(maxProcsFileBytes)), nil)
	}
	var entries []procEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		return newCleanupCause("evidence", err.Error(), err)
	}

	deadline := time.Now().Add(timeout)
	for _, e := range entries {
		role := classifyRole(e.Role)
		isGroup := role == "agent"
		for {
			alive, verr := verifyLeftover(e)
			if verr != nil {
				if isGroup && errors.Is(verr, errGroupLeaderAbsent) {
					if err := stopRecordedChild(filepath.Dir(procsPath), e.PID, deadline); err != nil {
						return err
					}
					continue
				}
				return verr
			}
			if !alive {
				break
			}
			if isGroup {
				if err := killPID(-e.PID); err != nil {
					return wrapKillErr(err, e.PID, role)
				}
			} else {
				if err := killPID(e.PID); err != nil {
					return wrapKillErr(err, e.PID, role)
				}
			}
			if time.Now().After(deadline) {
				return newCleanupCause("deadline", fmt.Sprintf("process(es) for pid %d did not fully exit within %s", e.PID, timeout), nil)
			}
			time.Sleep(2 * time.Millisecond)
		}
	}
	return nil
}

var errGroupLeaderAbsent = errors.New("recorded group leader is absent")

// stopRecordedChild uses the child process's own persisted identity. It
// never sends a group signal when the original leader cannot be verified.
func stopRecordedChild(home string, pgid int, deadline time.Time) error {
	path := filepath.Join(home, fmt.Sprintf("child-%d.json", pgid))
	for {
		data, err := os.ReadFile(path) //nolint:gosec // path is derived from a harness-owned home and numeric pid
		if err == nil {
			var id procs.Identity
			if json.Unmarshal(data, &id) == nil && id.PID > 1 && id.StartTime > 0 && id.GroupID == pgid {
				alive, verifyErr := VerifySingleLeftover(id.PID, id.StartTime)
				if verifyErr != nil {
					return verifyErr
				}
				if !alive {
					groupAlive, groupErr := processGroupLiveness(pgid)
					if groupErr == nil && !groupAlive {
						return nil
					}
					if groupErr != nil {
						return newCleanupCause("child-evidence", fmt.Sprintf("checking group %d after recorded child exit: %v", pgid, groupErr), groupErr)
					}
					return newCleanupCause("child-evidence", fmt.Sprintf("recorded child %d is gone while group %d remains live", id.PID, pgid), nil)
				}
				if !time.Now().Before(deadline) {
					return newCleanupCause("deadline", fmt.Sprintf("recorded child %d in group %d did not exit before cleanup deadline", id.PID, pgid), nil)
				}
				if err := killPID(id.PID); err != nil {
					return wrapKillErr(err, id.PID, "agent-child")
				}
				time.Sleep(2 * time.Millisecond)
				return nil
			}
			return newCleanupCause("child-evidence", fmt.Sprintf("invalid child identity for group %d", pgid), nil)
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if !time.Now().Before(deadline) {
			groupAlive, groupErr := processGroupLiveness(pgid)
			if groupErr == nil && !groupAlive {
				return nil
			}
			if groupErr != nil {
				return newCleanupCause("child-evidence", fmt.Sprintf("checking group %d without a child record: %v", pgid, groupErr), groupErr)
			}
			return newCleanupCause("child-evidence", fmt.Sprintf("no attributable child identity for live group %d", pgid), nil)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// unsafePID reports whether pid must never be signalled, regardless of
// what procs.json claims: not a real process-identifying number (<= 1,
// which as a negated group id would be kill(-1, sig) or kill(0, sig) --
// "every process this caller may signal", not one leftover process), or
// this process's own PID or process group. A malformed or corrupted
// procs.json record naming any of these is exactly the case
// verifyLeftover must fail closed on, since signalling it would not be
// cleaning up a leftover process at all.
func unsafePID(pid int) error {
	if pid <= 1 {
		return newCleanupCause("identity", fmt.Sprintf("refusing to signal pid %d from procs.json: not a valid leftover-process record", pid), nil)
	}
	if pid == os.Getpid() {
		return newCleanupCause("identity", fmt.Sprintf("refusing to signal pid %d from procs.json: it is this process's own pid", pid), nil)
	}
	if pid == syscall.Getpgrp() {
		return newCleanupCause("identity", fmt.Sprintf("refusing to signal pid %d from procs.json: it is this process's own process group", pid), nil)
	}
	return nil
}

// verifyLeftover reports whether e's recorded process (or, for a group
// entry, its process group) is still alive and still safe to signal.
// alive is false, with err nil, once nothing remains to kill -- not a
// failure, the ordinary end of a cleanup poll loop. err is non-nil, with
// nothing signalled, when the record cannot be trusted at all: an unsafe
// pid (unsafePID), a record from before start-time tracking or otherwise
// malformed (StartTime == 0), or a live process whose start time no
// longer matches what was recorded -- the OS has reused e.PID for an
// unrelated process since this entry was written. Called immediately
// before every signal KillLeftoverProcesses sends, including retries
// within the same entry's poll loop, so a PID that changes hands mid-loop
// is caught on the very next iteration rather than only once up front.
func verifyLeftover(e procEntry) (alive bool, err error) {
	if e.Role == "agent" {
		return VerifyGroupLeftover(e.PID, e.StartTime)
	}
	return VerifySingleLeftover(e.PID, e.StartTime)
}

// VerifySingleLeftover reports whether a plain non-group leftover
// process is still alive and safe to signal: only once unsafePID has
// cleared pid, startTime is non-zero, and a live process still exists
// under pid with exactly that start time. Exported so another engine's
// own leftover-process cleanup can apply the same identity check this
// package's KillLeftoverProcesses applies, instead of signalling a
// recorded PID on its numeric value alone.
func VerifySingleLeftover(pid int, startTime int64) (alive bool, err error) {
	if err := unsafePID(pid); err != nil {
		return false, err
	}
	live, err := procs.DefaultLookup(pid)
	if errors.Is(err, procs.ErrProcessNotFound) {
		return false, nil // already gone -- nothing to signal, not a failure, regardless of startTime
	}
	if err != nil {
		return false, newCleanupCause("evidence", fmt.Sprintf("looking up pid %d: %v", pid, err), err)
	}
	if startTime <= 0 {
		return false, newCleanupCause("identity", fmt.Sprintf("pid %d is alive but has no recorded start time to verify against: refusing to signal it", pid), nil)
	}
	if live.StartTime != startTime {
		return false, newCleanupCause("identity", fmt.Sprintf("pid %d now has start time %d, recorded start time was %d: the OS has reused this pid; refusing to signal it", pid, live.StartTime, startTime), nil)
	}
	return true, nil
}

// VerifyGroupLeftover authorizes a group signal only while the recorded
// leader is live, leads that group, and has its recorded start-time token.
// An absent leader with surviving members requires individual child
// identity evidence; a numeric group id alone never proves ownership.
func VerifyGroupLeftover(pid int, startTime int64) (alive bool, err error) {
	if err := unsafePID(pid); err != nil {
		return false, err
	}
	if startTime <= 0 {
		alive, probeErr := processGroupLiveness(pid)
		if probeErr == nil && !alive {
			return false, nil
		}
		if probeErr != nil {
			return false, newCleanupCause("evidence", fmt.Sprintf("checking group %d with invalid start time: %v", pid, probeErr), probeErr)
		}
		return false, newCleanupCause("identity", fmt.Sprintf("group %d has no valid recorded start time: refusing to signal", pid), nil)
	}
	live, err := procs.DefaultLookup(pid)
	if errors.Is(err, procs.ErrProcessNotFound) {
		alive, probeErr := processGroupLiveness(pid)
		if probeErr != nil {
			return false, probeErr
		}
		if alive {
			return false, fmt.Errorf("group %d has live members but its recorded leader is absent: %w", pid, errGroupLeaderAbsent)
		}
		return false, nil
	}
	if err != nil {
		return false, newCleanupCause("evidence", fmt.Sprintf("looking up group leader pid %d: %v", pid, err), err)
	}
	if live.StartTime != startTime {
		return false, newCleanupCause("identity", fmt.Sprintf("pid %d now has start time %d, recorded start time was %d: the OS has reused this pid; refusing to signal process group %d", pid, live.StartTime, startTime, pid), nil)
	}
	if live.GroupID != pid {
		return false, newCleanupCause("identity", fmt.Sprintf("pid %d is alive but no longer leads process group %d: refusing to signal it", pid, pid), nil)
	}
	return true, nil
}

// signalFailureError is wrapKillErr's own structured result: a failed
// SIGKILL attempt against pid, attributed by the caller to the recorded
// entry's role (exposed as typed fields, not just baked into text) --
// so a caller such as TagCleanupFailure can identify this one specific
// shape, and which role produced it, by type and field value instead of
// by matching the formatted message against a fixed substring. A
// substring match is exactly what pass 1's review flagged as unsafe
// here: any error whose own formatted text happens to contain that same
// substring -- for instance an *os.PathError opening a path under a
// crafted or merely coincidental ONRISE_HOME whose name embeds it --
// would otherwise be misidentified as this one shape and lose its real
// diagnosis (Factory #100 pass 1 review).
//
// Error() reproduces exactly the text
// fmt.Errorf("signaling pid %d (role=%q): %w", pid, role, err) produced
// before this type existed, so every existing text-based consumer of
// that formatted line -- in particular spike/harness/run.go's
// classifyCleanupEPerm, which matches the fully formatted child-stderr
// line, never this error's Go type -- keeps matching exactly as before.
type signalFailureError struct {
	pid  int
	role string
	err  error
}

func (e *signalFailureError) Error() string {
	return fmt.Sprintf("signaling pid %d (role=%q): %v", e.pid, e.role, e.err)
}

func (e *signalFailureError) Unwrap() error { return e.err }

// wrapKillErr names the pid and role a signal failure -- already
// resolved for ESRCH ("no such process") by the caller -- tried to
// reach, so a failure such as EPERM says which of procs.json's possibly
// several recorded entries it came from instead of surfacing a bare
// "operation not permitted" with no way to tell which PID, or whether it
// was a lone process or a process group, triggered it. The caller verifies
// identity before every signal; this only annotates an unresolved failure.
func wrapKillErr(err error, pid int, role string) error {
	if err == nil {
		return nil
	}
	return &signalFailureError{pid: pid, role: role, err: err}
}

// cleanupCauseError marks an error KillLeftoverProcesses can return with
// one of CleanupFailureClass's fixed, bounded causes -- assigned once, at
// the exact call site that constructs the error, never inferred
// afterward by matching any error's own formatted text. That text can
// embed a dynamic path (procsPath, a child-record home directory), pid,
// or duration no caller controls, and pass 1's review found exactly this
// kind of value can coincidentally (or deliberately) contain the literal
// wording this package's own other diagnostics use, which text matching
// would then misclassify (Factory #100 pass 1 review). msg is exactly
// the message that call site always produced, so no existing behavior or
// test assertion on the formatted error text changes; err, when non-nil,
// keeps a caller's errors.Is/As reaching the original cause.
type cleanupCauseError struct {
	cause string
	msg   string
	err   error
}

func (e *cleanupCauseError) Error() string { return e.msg }
func (e *cleanupCauseError) Unwrap() error { return e.err }

// newCleanupCause builds a cleanupCauseError reporting class as its
// CleanupFailureClass answer, with msg as its exact message text and
// cause (which may be nil) wrapped for errors.Is/As.
func newCleanupCause(class, msg string, cause error) error {
	return &cleanupCauseError{cause: class, msg: msg, err: cause}
}

// CleanupFailureClass reduces an error KillLeftoverProcesses can return to
// one of a small, fixed set of safe diagnostic classes -- "deadline",
// "identity", "evidence", "child-evidence", or "other" -- never err's own
// text, which can carry a pid, a filesystem path, or a role string this
// function has no business reproducing. It is for a caller that must
// report which kind of cleanup failure occurred (over a child process's
// stderr, eventually a CI log) without ever embedding any of that
// (Factory #100's K2 cleanup classification gap).
//
// A signal failure wrapKillErr produced for the agent-role group entry
// (always exactly syscall.EPERM, see wrapKillErr's own doc) is
// deliberately excluded by this function's one caller, TagCleanupFailure,
// never routed through here at all: spike/harness/run.go's own
// classifyCleanupEPerm already decomposes that one shape into a far more
// specific diagnostic (role, pgid, errno=EPERM) than this coarser class
// could add.
//
// Matching is purely by type -- cleanupCauseError's own pre-assigned
// cause, then the standard library's *os.PathError/json decode error
// types for the plain file-I/O and JSON failures KillLeftoverProcesses's
// own file-reading preamble can still return unwrapped -- never a
// regular expression or substring search over any error's formatted
// text (pass 1 review): a dynamic path, pid, role, or duration embedded
// in that text can therefore never steer this function's answer, by
// coincidence or by construction. Anything this does not recognize,
// including an "agent-child" role signalFailureError (wrapKillErr from
// stopRecordedChild, whose role classifyCleanupEPerm's own enum never
// matches), falls safely to "other" rather than guessing from text.
func CleanupFailureClass(err error) string {
	if err == nil {
		return ""
	}
	var cause *cleanupCauseError
	if errors.As(err, &cause) {
		return cause.cause
	}
	var pathErr *os.PathError
	if errors.As(err, &pathErr) {
		return "evidence"
	}
	var syntaxErr *json.SyntaxError
	var unmarshalErr *json.UnmarshalTypeError
	if errors.As(err, &syntaxErr) || errors.As(err, &unmarshalErr) {
		return "evidence"
	}
	return "other"
}

// TagCleanupFailure annotates err, returned by KillLeftoverProcesses, with
// a fixed "cleanup-stage=<class>: " prefix spike/harness/run.go's own
// classifyChildStderr can decompose into one of CleanupFailureClass's safe
// labels (Factory #100's K2 cleanup classification gap) -- except for the
// one shape classifyCleanupEPerm already decomposes with far more detail
// (an agent-role group signal failure), which is returned untouched so
// that existing, more specific diagnostic is never replaced by this
// coarser one.
//
// That one shape is identified by type and field -- a *signalFailureError
// whose role is exactly "agent" -- never by matching err's formatted text
// against a fixed substring: pass 1's review found a substring check here
// would wrongly exempt an unrelated error (e.g. an *os.PathError opening a
// path under a home directory whose name happens to contain the same
// substring) from ever being classified at all.
//
// The role check alone is not enough, though (pass 2 review):
// wrapKillErr never restricts what error it wraps, so a
// *signalFailureError with role "agent" can in principle carry anything,
// not only the syscall.EPERM every real caller in this file happens to
// pass today. classifyCleanupEPerm's own regex only matches when the
// formatted line ends, immediately after the role parenthetical, in
// exactly "operation not permitted" and nothing else -- which is only
// ever true when sig.err is the bare syscall.EPERM value itself, never
// one merely satisfying errors.Is(sig.err, syscall.EPERM) through a
// wrapping layer (whose own %v text would add a prefix before "operation
// not permitted", breaking that anchor) and never any other errno. So
// the exemption additionally requires sig.err == syscall.EPERM exactly:
// a genuine, precisely parseable agent EPERM. Anything else with role
// "agent" -- a different errno, or EPERM reached only through a wrapper
// -- still gets CleanupFailureClass's bounded label below, rather than
// being silently exempted from classification like the EPERM shape.
//
// err is still wrapped (%w) in the tagged case, so a caller that
// inspects the result with errors.Is/As continues to see the original
// cause.
func TagCleanupFailure(err error) error {
	if err == nil {
		return nil
	}
	var sig *signalFailureError
	if errors.As(err, &sig) && sig.role == "agent" && sig.err == syscall.EPERM {
		return err
	}
	return fmt.Errorf("cleanup-stage=%s: %w", CleanupFailureClass(err), err)
}

// killPID sends SIGKILL to pid (negative to target a process group),
// treating "no such process" as success.
func killPID(pid int) error {
	if pid == 0 {
		return nil
	}
	err := signalPID(pid, syscall.SIGKILL)
	if pid < 0 {
		return ResolveGroupSignalError(-pid, err)
	}
	if err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}

var signalPID = syscall.Kill

// ResolveGroupSignalError accepts EPERM only when a fresh process-table
// reading proves the group has no live members after the failed signal.
func ResolveGroupSignalError(pgid int, signalErr error) error {
	if errors.Is(signalErr, syscall.ESRCH) || signalErr == nil {
		return nil
	}
	if !errors.Is(signalErr, syscall.EPERM) {
		return signalErr
	}
	if _, lookupErr := procs.DefaultLookup(pgid); !errors.Is(lookupErr, procs.ErrProcessNotFound) {
		return signalErr
	}
	alive, probeErr := processGroupLiveness(pgid)
	if probeErr == nil && !alive {
		return nil
	}
	if probeErr != nil {
		return fmt.Errorf("group %d signal denied and absence could not be proved: %w", pgid, probeErr)
	}
	return signalErr
}

// ProcessGroupAlive reports whether any genuinely running (not merely
// zombie) process remains in the process group whose ID is pgid.
// docs/MVP/tasks.md "Reconciling external effects" rule 2 ("kill the
// whole process tree, don't rely on PIDs alone") applies just as much to
// checking as it does to killing: a group's original leader can have
// exited on its own (e.g. when its stdout pipe broke) while a child it
// spawned, which inherits the same group unless it calls setpgid itself,
// is still running. This cannot be answered with a single
// kill(-pgid, 0): a process signal-killed moments ago is briefly a
// zombie, visible to kill(2) as "existing" right up until its parent (or
// the kernel's subreaper) reaps it, which would make a just-finished,
// successful cleanup look like a leak. Enumerating every process's own
// group membership and state, as this does, is the only way to tell the
// two apart.
func ProcessGroupAlive(pgid int) bool {
	alive, err := processGroupLiveness(pgid)
	if err != nil {
		// processGroupLiveness could not determine an answer either way
		// (both the /proc scan and the ps fallback failed): never
		// conflate "could not tell" with "confirmed gone". Reporting
		// alive here is the conservative choice for every existing
		// caller of this bool-returning function -- CheckI5 then
		// reports a (possibly false) leftover instead of silently
		// passing, and a kill-until-dead poll loop keeps retrying
		// instead of declaring success early. VerifyGroupLeftover does
		// not go through this: it calls processGroupLiveness directly
		// so it sees the error itself and fails closed rather than
		// guessing "alive" and proceeding to signal an unverified group.
		return true
	}
	return alive
}

// processGroupLiveness is ProcessGroupAlive's own logic, but honest
// about the case neither detection method can answer at all: err is
// non-nil only when both the /proc scan (Linux) and the ps fallback
// (e.g. macOS) failed to produce a reading, never when they succeeded
// in reporting zero live members -- that is alive=false, err=nil, a
// confirmed answer, not a failure. Kept separate from ProcessGroupAlive
// so a caller that must never treat "could not tell" as "confirmed
// absent" (VerifyGroupLeftover) can see the distinction.
var processGroupLiveness = readProcessGroupLiveness

func readProcessGroupLiveness(pgid int) (alive bool, err error) {
	if pgid <= 0 {
		return false, nil
	}
	if alive, ok, err := processGroupAliveViaProc(pgid); err != nil {
		return false, err
	} else if ok {
		return alive, nil
	}
	return processGroupAliveViaPS(pgid)
}

// processGroupAliveViaProc answers processGroupLiveness by reading every
// /proc/<pid>/stat line (Linux only; ok is false elsewhere, or if /proc
// cannot be listed at all, so the caller falls back to ps).
var readProcStatFile = os.ReadFile

func processGroupAliveViaProc(pgid int) (alive, ok bool, scanErr error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return false, false, nil
	}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		data, err := readProcStatFile(fmt.Sprintf("/proc/%d/stat", pid)) //nolint:gosec // pid comes from reading /proc's own directory listing
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ESRCH) {
				scanErr = fmt.Errorf("reading /proc/%d/stat: %w", pid, err)
			}
			continue
		}
		state, gotPgrp, parsed := parseProcStat(data)
		if !parsed {
			scanErr = fmt.Errorf("parsing /proc/%d/stat: incomplete process-table reading", pid)
		}
		if parsed && gotPgrp == pgid && state != 'Z' && state != 'X' {
			return true, true, nil
		}
	}
	return false, true, scanErr
}

// psGroupSnapshot runs the ps command processGroupAliveViaPS parses,
// overridden by tests that need to inject a failure without depending on
// a real ps error (e.g. a nonexistent binary).
var psGroupSnapshot = func() ([]byte, error) {
	return exec.Command("ps", "-axo", "pgid=,state=").Output() //nolint:gosec // fixed arguments, no external input
}

// processGroupAliveViaPS answers processGroupLiveness on platforms
// without /proc (e.g. macOS) by shelling out to the standard `ps`
// utility, present by default on macOS and other Unixes, so this stays
// stdlib-only: no new go.mod dependency. A ps failure is reported as an
// error, never as alive=false: conflating "ps itself failed" with
// "confirmed no live members" is exactly the mistake that would let
// VerifyGroupLeftover treat an unreadable process table as reliable
// absence proof and signal a group it never actually confirmed was
// empty.
func processGroupAliveViaPS(pgid int) (alive bool, err error) {
	out, err := psGroupSnapshot()
	if err != nil {
		return false, fmt.Errorf("running ps to check process group %d: %w", pgid, err)
	}
	want := strconv.Itoa(pgid)
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != want {
			continue
		}
		if !strings.HasPrefix(fields[1], "Z") && !strings.HasPrefix(fields[1], "X") {
			return true, nil
		}
	}
	return false, nil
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
	if data, err := readProcStatFile(fmt.Sprintf("/proc/%d/stat", pid)); err == nil { //nolint:gosec // pid is a harness-controlled integer, and this path only exists on Linux's /proc
		state, _, ok := parseProcStat(data)
		return ok && (state == 'Z' || state == 'X')
	}

	out, err := exec.Command("ps", "-o", "state=", "-p", fmt.Sprintf("%d", pid)).Output() //nolint:gosec // pid is a harness-controlled integer, not external input
	if err != nil {
		return false
	}
	state := strings.TrimSpace(string(out))
	return strings.HasPrefix(state, "Z") || strings.HasPrefix(state, "X")
}

// parseProcStat parses the state character (field 3) and the process
// group ID (field 5) of a /proc/<pid>/stat line, accounting for the
// executable-name field possibly containing spaces inside parentheses.
func parseProcStat(stat []byte) (state byte, pgrp int, ok bool) {
	s := string(stat)
	close := strings.LastIndex(s, ")")
	if close < 0 || close+2 > len(s) {
		return 0, 0, false
	}
	rest := strings.TrimSpace(s[close+1:])
	fields := strings.Fields(rest)
	if len(fields) < 3 || len(fields[0]) == 0 {
		return 0, 0, false
	}
	pgrp, err := strconv.Atoi(fields[2])
	if err != nil {
		return 0, 0, false
	}
	return fields[0][0], pgrp, true
}
