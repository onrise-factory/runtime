// Package stub implements one Engine type, registered under four fixed
// names for the recovery harness's own tests. Three boolean flags select
// which, if any, of the three known-broken behaviors the registered
// instance has: "stub" has none (behaves correctly at every kill point),
// and "stub-missing-marker", "stub-double-approval" and "stub-leaked-child"
// each flip exactly one flag, so the harness's invariant checks have a
// known answer to test against.
package stub

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/onrise-factory/runtime/spike/fakegithub/ghlog"
	"github.com/onrise-factory/runtime/spike/harness"
)

func intentPath(env *harness.Env) string   { return filepath.Join(env.Home, "intent.json") }
func decisionPath(env *harness.Env) string { return filepath.Join(env.Home, "decision.json") }
func procsPath(env *harness.Env) string    { return filepath.Join(env.Home, "procs.json") }
func commitsPath(env *harness.Env) string  { return filepath.Join(env.Home, "commits.json") }
func countedPath(env *harness.Env) string  { return filepath.Join(env.Home, "counted_approvals.jsonl") }

func marker(run harness.RunSpec) string {
	return run.RunID + "/" + run.AttemptID
}

// --- intent (K1) ---

func recordIntent(env *harness.Env, run harness.RunSpec) error {
	b, err := json.Marshal(run)
	if err != nil {
		return err
	}
	return os.WriteFile(intentPath(env), b, 0o600)
}

// --- commits (I2) ---

type commitPair struct {
	Base   string `json:"base"`
	Result string `json:"result"`
}

func recordCommits(env *harness.Env, c commitPair) error {
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return os.WriteFile(commitsPath(env), b, 0o600)
}

// LoadCommits returns the base/result commits an engine recorded for env,
// for tests and the (future) orchestrator to feed into harness.CheckI2.
func LoadCommits(env *harness.Env) (base, result string, err error) {
	data, err := os.ReadFile(commitsPath(env)) //nolint:gosec // env.Home is a harness-controlled per-iteration directory, never external input
	if err != nil {
		return "", "", err
	}
	var c commitPair
	if err := json.Unmarshal(data, &c); err != nil {
		return "", "", err
	}
	return c.Base, c.Result, nil
}

// --- git worktree helpers (I2) ---

func runGit(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...) //nolint:gosec // dir is a harness-controlled worktree path, never external input
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=fakeagent", "GIT_AUTHOR_EMAIL=fakeagent@example.invalid",
		"GIT_COMMITTER_NAME=fakeagent", "GIT_COMMITTER_EMAIL=fakeagent@example.invalid",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %v: %w: %s", args, err, out)
	}
	return strings.TrimSpace(string(out)), nil
}

// initWorktreeRepo makes dir a git repo with one (possibly empty) commit,
// so there is always a real base commit to record, regardless of whether
// the worktree had any files yet.
func initWorktreeRepo(dir string) (commit string, err error) {
	if _, err := runGit(dir, "init", "-q"); err != nil {
		return "", err
	}
	if _, err := runGit(dir, "commit", "-q", "--allow-empty", "-m", "base"); err != nil {
		return "", err
	}
	return runGit(dir, "rev-parse", "HEAD")
}

// commitWorktree commits every change currently in dir (the agent's edit)
// and returns the new commit, leaving the worktree clean.
func commitWorktree(dir, msg string) (commit string, err error) {
	if _, err := runGit(dir, "add", "-A"); err != nil {
		return "", err
	}
	if _, err := runGit(dir, "commit", "-q", "--allow-empty", "-m", msg); err != nil {
		return "", err
	}
	return runGit(dir, "rev-parse", "HEAD")
}

// --- fake GitHub HTTP client (I1) ---

type commentDTO struct {
	ID   string `json:"id"`
	Body string `json:"body"`
}

func postCommentHTTP(addr, id, body string) error {
	b, err := json.Marshal(commentDTO{ID: id, Body: body})
	if err != nil {
		return err
	}
	resp, err := http.Post(addr+"/comments", "application/json", bytes.NewReader(b)) //nolint:gosec // addr is the harness-controlled fake GitHub address, never external input
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("POST %s/comments: status %d", addr, resp.StatusCode)
	}
	return nil
}

func getCommentsHTTP(addr string) ([]commentDTO, error) {
	resp, err := http.Get(addr + "/comments") //nolint:gosec // addr is the harness-controlled fake GitHub address, never external input
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	var out []commentDTO
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

func markerAlreadyPostedHTTP(addr, m string) (bool, error) {
	comments, err := getCommentsHTTP(addr)
	if err != nil {
		return false, err
	}
	for _, c := range comments {
		if harness.ExtractMarker(c.Body) == m {
			return true, nil
		}
	}
	return false, nil
}

// --- approval decision persistence (K6/I3) ---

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

// appendCountedApproval records that the engine has counted d: the
// observable-after-a-kill record harness.CheckI3 reads, distinct from the
// fake GitHub delivery log (a decision can be delivered more than once
// without that alone being a violation).
func appendCountedApproval(env *harness.Env, d harness.ApprovalDecision) error {
	f, err := os.OpenFile(countedPath(env), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600) //nolint:gosec // env.Home is a harness-controlled per-iteration directory, never external input
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	rec := ghlog.ApprovalRecord{Gate: d.Gate, Attempt: d.Attempt, Approver: d.Approver, Approved: d.Approved}
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	_, err = f.Write(append(b, '\n'))
	return err
}

func isApprovalCounted(env *harness.Env, d harness.ApprovalDecision) (bool, error) {
	data, err := os.ReadFile(countedPath(env)) //nolint:gosec // env.Home is a harness-controlled per-iteration directory, never external input
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	want := d.Gate + "/" + d.Attempt + "/" + d.Approver
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var rec ghlog.ApprovalRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			return false, err
		}
		if rec.Gate+"/"+rec.Attempt+"/"+rec.Approver == want {
			return true, nil
		}
	}
	return false, nil
}

// --- leftover process tracking (I5) ---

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

// killGroup sends SIGKILL to every process in pgid's process group (a
// negative PID targets the group), treating "no such process" as success.
// Because the agent is started with Setpgid (see agent.go), pgid equals
// the agent's own PID, so this one syscall stops the agent and every
// process it spawned — including after a restart, since procs.json
// persists the PID in Env.Home rather than relying on an in-process
// handle that a fresh process would not have.
func killGroup(pgid int) error {
	if pgid <= 0 {
		return nil
	}
	err := syscall.Kill(-pgid, syscall.SIGKILL)
	if err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}

// cleanupLeftoverProcesses kills anything still alive from procs.json. It
// is idempotent and safe to call whether or not anything is actually
// running (e.g. a prior Cancel or a natural exit already cleaned up).
func cleanupLeftoverProcesses(env *harness.Env) error {
	entries, err := readProcs(env)
	if err != nil {
		return err
	}
	for _, p := range entries {
		if p.Role != "agent" {
			continue
		}
		if harness.ProcessAlive(p.PID) {
			if err := killGroup(p.PID); err != nil {
				return err
			}
		}
	}
	return nil
}
