// Package stub implements four fixed Engine implementations registered for
// the recovery harness's own tests: "stub" behaves correctly at every kill
// point, and "stub-missing-marker", "stub-double-approval" and
// "stub-leaked-child" each break exactly one recovery invariant in a known
// way, so the harness's invariant checks can be exercised against a known
// answer.
package stub

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"syscall"

	"github.com/onrise-factory/runtime/spike/fakegithub/ghlog"
	"github.com/onrise-factory/runtime/spike/harness"
)

func ghlogPath(env *harness.Env) string {
	return filepath.Join(env.Home, "fakegithub.log.jsonl")
}

func decisionPath(env *harness.Env) string {
	return filepath.Join(env.Home, "decision.json")
}

func procsPath(env *harness.Env) string {
	return filepath.Join(env.Home, "procs.json")
}

func marker(run harness.RunSpec) string {
	return run.RunID + "/" + run.AttemptID
}

func openLog(env *harness.Env) (*ghlog.Log, error) {
	return ghlog.Open(ghlogPath(env))
}

func markerAlreadyPosted(env *harness.Env, m string) (bool, error) {
	log, err := openLog(env)
	if err != nil {
		return false, err
	}
	defer func() { _ = log.Close() }()
	comments, err := log.Comments()
	if err != nil {
		return false, err
	}
	for _, c := range comments {
		if c.Marker == m {
			return true, nil
		}
	}
	return false, nil
}

func postComment(env *harness.Env, run harness.RunSpec, m string) error {
	log, err := openLog(env)
	if err != nil {
		return err
	}
	defer func() { _ = log.Close() }()
	return log.Append("comment", ghlog.CommentRecord{ID: run.AttemptID, Body: "result for " + run.AttemptID, Marker: m})
}

func approvalKey(d harness.ApprovalDecision) string {
	return d.Gate + "/" + d.Attempt + "/" + d.Approver
}

func approvalAlreadyCounted(env *harness.Env, d harness.ApprovalDecision) (bool, error) {
	log, err := openLog(env)
	if err != nil {
		return false, err
	}
	defer func() { _ = log.Close() }()
	approvals, err := log.Approvals()
	if err != nil {
		return false, err
	}
	want := approvalKey(d)
	for _, a := range approvals {
		got := harness.ApprovalDecision{Gate: a.Gate, Attempt: a.Attempt, Approver: a.Approver}
		if approvalKey(got) == want {
			return true, nil
		}
	}
	return false, nil
}

func countApproval(env *harness.Env, d harness.ApprovalDecision) error {
	log, err := openLog(env)
	if err != nil {
		return err
	}
	defer func() { _ = log.Close() }()
	return log.Append("approval", ghlog.ApprovalRecord{Gate: d.Gate, Attempt: d.Attempt, Approver: d.Approver, Approved: d.Approved})
}

func persistDecision(env *harness.Env, d harness.ApprovalDecision) error {
	b, err := json.Marshal(d)
	if err != nil {
		return err
	}
	return os.WriteFile(decisionPath(env), b, 0o600)
}

func loadDecision(env *harness.Env) (harness.ApprovalDecision, bool, error) {
	data, err := os.ReadFile(decisionPath(env)) //nolint:gosec // env.Home is a harness-controlled per-iteration directory, never external input
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return harness.ApprovalDecision{}, false, nil
		}
		return harness.ApprovalDecision{}, false, err
	}
	var d harness.ApprovalDecision
	if err := json.Unmarshal(data, &d); err != nil {
		return harness.ApprovalDecision{}, false, err
	}
	return d, true, nil
}

// procEntry mirrors the shape spike/harness's CheckI5 reads from procs.json.
type procEntry struct {
	PID  int    `json:"pid"`
	Role string `json:"role"`
}

func writeProcs(env *harness.Env, entries []procEntry) error {
	b, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	return os.WriteFile(procsPath(env), b, 0o600)
}

func readProcs(env *harness.Env) ([]procEntry, error) {
	data, err := os.ReadFile(procsPath(env)) //nolint:gosec // env.Home is a harness-controlled per-iteration directory, never external input
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var entries []procEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		return nil, err
	}
	return entries, nil
}

// killPID sends SIGKILL to pid, treating "no such process" as success since
// the process may have already exited on its own.
func killPID(pid int) error {
	if pid <= 0 {
		return nil
	}
	err := syscall.Kill(pid, syscall.SIGKILL)
	if err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}
