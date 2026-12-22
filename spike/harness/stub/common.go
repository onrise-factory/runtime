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
	"time"

	"github.com/onrise-factory/runtime/spike/harness"
)

func intentPath(env *harness.Env) string   { return filepath.Join(env.Home, "intent.json") }
func decisionPath(env *harness.Env) string { return filepath.Join(env.Home, "decision.json") }
func procsPath(env *harness.Env) string    { return filepath.Join(env.Home, "procs.json") }
func commitsPath(env *harness.Env) string  { return filepath.Join(env.Home, "commits.json") }
func postedPath(env *harness.Env) string   { return filepath.Join(env.Home, "posted.json") }

func marker(run harness.RunSpec) string {
	return run.RunID + "/" + run.Step + "/" + run.AttemptID
}

// validEnvHome rejects an empty or non-absolute env.Home. Every path
// function above joins a filename onto env.Home with filepath.Join,
// which happily returns a path relative to the caller's current working
// directory when env.Home is "" or itself relative, rather than failing;
// every writer and reader below that resolves a state file through one
// of those paths calls this first, so a kill-harness test (or any other
// caller) that forgets to set up Env.Home fails loudly instead of
// scattering state files across the working directory.
func validEnvHome(env *harness.Env) error {
	if env.Home == "" {
		return fmt.Errorf("env.Home must not be empty")
	}
	if !filepath.IsAbs(env.Home) {
		return fmt.Errorf("env.Home must be an absolute path, got %q", env.Home)
	}
	return nil
}

// atomicWriteFile writes data to path by writing it to a temporary file
// in the same directory first, then renaming it into place. A real
// SIGKILL can land at any point after a kill-point announcement,
// including mid-write of whatever this attempt's engine does next; a
// plain os.WriteFile left truncated or partially written by such a kill
// would corrupt a state file every later Resume depends on reading.
// Rename is atomic on the same filesystem, so a reader of path only ever
// sees path's previous complete content or this write's complete
// content, never a mix of the two.
func atomicWriteFile(path string, data []byte, perm os.FileMode) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// --- intent (K1) ---

func recordIntent(env *harness.Env, run harness.RunSpec) error {
	if err := validEnvHome(env); err != nil {
		return err
	}
	b, err := json.Marshal(run)
	if err != nil {
		return err
	}
	return atomicWriteFile(intentPath(env), b, 0o600)
}

// --- commits (I2) ---

type commitPair struct {
	Base   string `json:"base"`
	Result string `json:"result"`
}

// recordCommits writes base and result (result may be "" if not yet
// known) to commits.json, so a kill right after either becomes known is
// recoverable on its own: recordCommits is called once right after the
// base commit exists (before K1) and again once the result commit exists
// (after K3).
func recordCommits(env *harness.Env, base, result string) error {
	if err := validEnvHome(env); err != nil {
		return err
	}
	b, err := json.Marshal(commitPair{Base: base, Result: result})
	if err != nil {
		return err
	}
	return atomicWriteFile(commitsPath(env), b, 0o600)
}

// LoadCommits returns the base/result commits an engine recorded for env,
// for tests and the (future) orchestrator to feed into harness.CheckI2.
// Result is "" if only the base commit has been recorded so far.
func LoadCommits(env *harness.Env) (base, result string, err error) {
	if err := validEnvHome(env); err != nil {
		return "", "", err
	}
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

// --- posted flag (K4/I1) ---

// isPosted reports whether this attempt's result comment was already
// durably confirmed posted -- recorded right after announcing K4, so a
// kill exactly at K4 (GitHub accepted the comment, but before the runtime
// recorded that) leaves this absent, which is the one window where the
// marker-check-before-posting behavior actually matters on resume.
func isPosted(env *harness.Env) (bool, error) {
	if err := validEnvHome(env); err != nil {
		return false, err
	}
	_, err := os.Stat(postedPath(env))
	if err == nil {
		return true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return false, err
}

func markPosted(env *harness.Env) error {
	if err := validEnvHome(env); err != nil {
		return err
	}
	return atomicWriteFile(postedPath(env), []byte("{}"), 0o600)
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

// resetWorktreeTo discards anything uncommitted and anything committed
// past commit, returning dir to exactly that commit -- rule 3 of
// docs/MVP/tasks.md "Reconciling external effects": "Return the worktree
// to a known state." It refuses to run at all unless dir passes
// confineToHome, since `git reset --hard` plus `git clean -fd` destroy
// real, unrelated work if ever pointed outside this iteration's own
// worktree.
func resetWorktreeTo(dir, home, commit string) error {
	if err := confineToHome(dir, home); err != nil {
		return err
	}
	if _, err := runGit(dir, "reset", "--hard", commit); err != nil {
		return err
	}
	_, err := runGit(dir, "clean", "-fd")
	return err
}

// confineToHome refuses unless dir -- resolved through any symlinks --
// sits strictly inside home and is itself a git worktree's toplevel, not
// some parent or subdirectory of one. Env.WorktreeDir is caller-supplied
// (ultimately from the orchestrator driving an iteration), so
// resetWorktreeTo must not trust it blindly before running destructive
// git commands against it.
func confineToHome(dir, home string) error {
	resolvedDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return fmt.Errorf("resolving worktree path %s: %w", dir, err)
	}
	resolvedHome, err := filepath.EvalSymlinks(home)
	if err != nil {
		return fmt.Errorf("resolving home path %s: %w", home, err)
	}

	rel, err := filepath.Rel(resolvedHome, resolvedDir)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("refusing to reset worktree %s: not strictly inside home %s", dir, home)
	}

	toplevel, err := runGit(resolvedDir, "rev-parse", "--show-toplevel")
	if err != nil {
		return fmt.Errorf("resolving git toplevel of %s: %w", dir, err)
	}
	resolvedToplevel, err := filepath.EvalSymlinks(toplevel)
	if err != nil {
		return fmt.Errorf("resolving git toplevel path %s: %w", toplevel, err)
	}
	if resolvedToplevel != resolvedDir {
		return fmt.Errorf("refusing to reset worktree %s: git toplevel %s is not the worktree itself", dir, resolvedToplevel)
	}
	return nil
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

// --- approval decision persistence (K6) ---

func persistDecision(env *harness.Env, d harness.ApprovalDecision) error {
	if err := validEnvHome(env); err != nil {
		return err
	}
	b, err := json.Marshal(d)
	if err != nil {
		return err
	}
	return atomicWriteFile(decisionPath(env), b, 0o600)
}

func loadDecision(env *harness.Env) (harness.ApprovalDecision, bool, error) {
	if err := validEnvHome(env); err != nil {
		return harness.ApprovalDecision{}, false, err
	}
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

// --- leftover process tracking (I5) ---

// procEntry mirrors the shape spike/harness's CheckI5 and
// KillLeftoverProcesses read from procs.json, StartTime included: without
// it, KillLeftoverProcesses has no recorded identity to verify a leftover
// PID against before signalling it, and fails closed instead (see its
// doc).
type procEntry struct {
	PID       int    `json:"pid"`
	Role      string `json:"role"`
	StartTime int64  `json:"start_time,omitempty"`
}

func writeProcs(env *harness.Env, entries []procEntry) error {
	if err := validEnvHome(env); err != nil {
		return err
	}
	b, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	return atomicWriteFile(procsPath(env), b, 0o600)
}

func readProcs(env *harness.Env) ([]procEntry, error) {
	if err := validEnvHome(env); err != nil {
		return nil, err
	}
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
// process it spawned -- including one that forks after the signal is
// sent, and including after a restart, since procs.json persists the PID
// in Env.Home rather than relying on an in-process handle that a fresh
// process would not have.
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

// killGroupUntilDead sends SIGKILL to pgid's process group and keeps
// re-sending it, on every poll tick, until harness.ProcessGroupAlive(pgid)
// reports false or timeout elapses. A single kill is not always enough:
// the agent forks its own child before logging spawn_child, so by the
// time this is called the fork has already happened and the child is
// already a group member -- but a busy machine can still delay that
// child's own scheduling or exit past a single confirmation poll, and
// re-sending SIGKILL every tick (harmless once a target is already dead;
// killGroup treats ESRCH as success) closes that gap instead of leaving
// the child to exit, unkilled, whenever the machine gets around to it.
func killGroupUntilDead(pgid int, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		// Checked before every signal, not just after: a group whose
		// only members are zombies awaiting reap still exists as a
		// kernel object, and on Darwin/XNU, kill(-pgid, SIGKILL)
		// against such a group can return EPERM (not ESRCH) because
		// killpg1 excludes zombies from eligible targets. Never
		// signalling a group already confirmed empty avoids depending
		// on that errno distinction.
		if !harness.ProcessGroupAlive(pgid) {
			return nil
		}
		if err := killGroup(pgid); err != nil {
			return err
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("process group %d did not fully exit within %s", pgid, timeout)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// killLeftoverGroupUntilDead is killGroupUntilDead's counterpart for
// cleanupLeftoverProcesses: pgid and startTime come from a procs.json
// record this process did not itself just create, possibly read back
// after a restart, never from a live in-process handle, so pgid is a
// bare number that may no longer name the group it once did. Unlike
// killGroupUntilDead, it re-verifies identity, via
// harness.VerifyGroupLeftover, immediately before every signal it
// sends, including retries.
func killLeftoverGroupUntilDead(pgid int, startTime int64, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		alive, err := harness.VerifyGroupLeftover(pgid, startTime)
		if err != nil {
			return err
		}
		if !alive {
			return nil
		}
		if err := killGroup(pgid); err != nil {
			return err
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("process group %d did not fully exit within %s", pgid, timeout)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// cleanupLeftoverProcesses kills, best-effort, the whole process group of
// every agent entry recorded in procs.json. It is idempotent and safe to
// call whether or not anything is actually running (e.g. the agent's own
// group was already stopped once its edit was captured, the ordinary
// case; this is only the fallback for a process an earlier, interrupted
// attempt left running). It does not first check whether the recorded
// PID itself is still alive: that PID is the group's leader, and the
// leader can have already exited (e.g. its stdout pipe broke when the
// runtime that started it was killed) while a child it spawned, sharing
// the same group, is still running -- the group is what must be killed,
// regardless of the leader's own fate. killGroupUntilDead re-verifies
// identity via harness.VerifyGroupLeftover before every signal; killing
// a process group id the OS has since reused for an unrelated group is
// the narrower residual risk that function's own doc describes.
func cleanupLeftoverProcesses(env *harness.Env) error {
	entries, err := readProcs(env)
	if err != nil {
		return err
	}
	for _, p := range entries {
		if p.Role != "agent" {
			continue
		}
		if err := killLeftoverGroupUntilDead(p.PID, p.StartTime, 5*time.Second); err != nil {
			return err
		}
	}
	return nil
}
