// Package worktree creates and manages one git worktree per run,
// against a single source repository, by shelling out to the git CLI.
//
// State invariants this package enforces:
//   - The recorded base SHA (the sidecar file under
//     "<root>/worktrees/.meta/<runID>.base") is authoritative for a
//     run's base commit once Create has written it. Nothing in this
//     package ever overwrites it with a different value for the same
//     runID.
//   - HEAD may legitimately move after Create returns: the agent that
//     runs inside the worktree commits there. Idempotent Create never
//     mistakes that movement for an inconsistency — it compares the
//     requested (resolved) base against the RECORDED base, never
//     against the worktree's current HEAD; only Reset moves HEAD back.
//   - The branch "onrise/<runID>" and the worktree directory at
//     "<root>/worktrees/<runID>" are owned by this run for as long as
//     its recorded base exists; no other run or process is expected to
//     touch either.
//   - Rollback (after an unsafe post-add re-validation, or a tip
//     mismatch that would otherwise make a retry reuse an existing
//     branch) undoes only what the current Create call itself created:
//     it never deletes a branch, admin entry or recorded base that
//     pre-dated the call, since that state may belong to another
//     still-valid attempt. In particular, neither Create nor its
//     rollback ever runs a repository-wide `git worktree prune`: that
//     would drop every other run's stale administrative entry too, not
//     only this run's own. Only Remove runs it, and only because the
//     caller is explicitly done with this one run — even there, prune
//     only drops the administrative entries of worktrees whose
//     directories are already gone, and never one that is locked (see
//     git-worktree(1)).
//
// Threat model: the sidecar file lives under ONRISE_HOME at mode 0700,
// owned by the OS user running this process. A different OS user
// tampering with it, or a malicious process running as that same user,
// is out of scope — the latter could edit any file this process can,
// including the worktree's own files, regardless of what this package
// checks. The sidecar is this package's own cheap idempotency cache,
// not the system of record: the caller's Store (RecordAttemptIntent,
// P1-09) is where a run's base commit is meant to be durably and
// authoritatively recorded; this package only returns the base commit
// so a caller can do that.
//
// addWorktree parses `git worktree list --porcelain` line by line (see
// containsControlChar) rather than with its -z form, so every path
// this package itself creates is kept free of newlines and other
// control characters by validateRoot. A newline in some OTHER
// registration's path could still make that registration's own record
// ambiguous in the listing, but producing one requires writing to the
// same repository's git directory — again a same-OS-user capability,
// already out of scope above. addWorktree's "branch already checked
// out elsewhere" safeguard is therefore best-effort against a
// registration tampered with that way, not a guarantee.
//
// Residual TOCTOU: Create validates the worktree root and run
// directory against the protected directories before running `git
// worktree add`, then re-validates both immediately after `git
// worktree add` succeeds, rolling back and returning ErrUnsafeRoot if
// the re-check now fails. Reset and Remove re-check, immediately before
// their destructive git/filesystem commands, that the path
// verifyWorktreeIdentity resolved is still a real directory, using that
// resolved path for the command itself rather than re-resolving the
// run path a second time. None of this fully closes the underlying
// race: the git CLI gives this package no way to hold an open
// directory handle across its own filesystem work, so a same-OS-user
// process racing this package's checks against ONRISE_HOME — already
// out of scope per the threat model above — could in principle still
// substitute a path in the instant between a check and the command
// that follows it.
package worktree

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// Status is the state of a run's worktree.
type Status int

const (
	StatusMissing Status = iota // runID was never created, or its directory no longer exists
	StatusClean
	StatusDirty
)

// String returns "missing", "clean" or "dirty".
func (s Status) String() string {
	switch s {
	case StatusMissing:
		return "missing"
	case StatusClean:
		return "clean"
	case StatusDirty:
		return "dirty"
	default:
		return fmt.Sprintf("worktree.Status(%d)", int(s))
	}
}

// StatusInfo is Manager.Status's result.
type StatusInfo struct {
	Status    Status
	Changed   []string // tracked-file paths with staged or unstaged changes (empty unless Dirty)
	Untracked []string // untracked file paths, "??" entries (empty unless Dirty)
}

// ErrBaseMismatch is wrapped into Create's error when runID already has
// a recorded worktree created from a different base commit.
var ErrBaseMismatch = errors.New("worktree: run already has a worktree created from a different base commit")

// postAddExtraProtected, when non-nil, is appended to the protected
// directory list used only for Create's post-`worktree add`
// re-validation (not the pre-validation that runs before it). Tests
// use it to deterministically exercise the rollback path without
// reproducing a genuine filesystem race; production code leaves it nil.
var postAddExtraProtected func() []string

// createLocks serializes Create's resolve -> compare -> worktree add ->
// rev-parse -> write-metadata sequence per source repository, keyed by
// the cleaned, symlink-resolved absolute path of that repository so the
// guarantee holds across separate Manager values built for the same
// repository and root, not only within one Manager (see design.md's
// "Orchestrator amendment").
var createLocks sync.Map // map[string]*sync.Mutex

func repoLock(sourceRepo string) *sync.Mutex {
	key := sourceRepo
	if abs, err := filepath.Abs(key); err == nil {
		key = abs
	}
	if resolved, err := filepath.EvalSymlinks(key); err == nil {
		key = resolved
	}
	actual, _ := createLocks.LoadOrStore(key, &sync.Mutex{})
	return actual.(*sync.Mutex)
}

type options struct {
	root   string
	logger *slog.Logger
}

// Option configures New.
type Option func(*options)

// WithRoot overrides the directory New uses instead of resolving
// ONRISE_HOME (env var) or ~/.onrise (default); worktrees are created
// under "<root>/worktrees/<runID>". Tests pass a t.TempDir().
func WithRoot(dir string) Option {
	return func(o *options) { o.root = dir }
}

// WithLogger sets the *slog.Logger New uses for its one possible
// permission-tightening warning (same contract as internal/blob/fs's
// WithLogger). Default: slog.Default().
func WithLogger(logger *slog.Logger) Option {
	return func(o *options) { o.logger = logger }
}

// Manager creates and manages one git worktree per run against a single
// source repository.
type Manager struct {
	sourceRepo  string
	root        string
	envHome     string
	worktreeDir string
	logger      *slog.Logger
}

// New resolves the ONRISE_HOME root (WithRoot, else $ONRISE_HOME, else
// ~/.onrise), creates "<root>/worktrees" at mode 0700 if missing or
// tightens a wider existing directory to 0700 with one warning, and
// returns a Manager bound to sourceRepo (an existing git repository's
// working directory or bare path; not validated by New itself — the
// first git command any method runs against it will fail clearly if it
// is not a repository). New does not shell out to git and does not
// check the installed git version; that check happens per call, in each
// exported method.
func New(sourceRepo string, opts ...Option) (*Manager, error) {
	o := options{logger: slog.Default()}
	for _, opt := range opts {
		opt(&o)
	}

	root, err := resolveRoot(o.root)
	if err != nil {
		return nil, err
	}

	// envHome is resolved independently of WithRoot: it is always
	// $ONRISE_HOME (or ~/.onrise) as the environment defines it, so
	// Create can refuse a configured root that reaches the *real*
	// ONRISE_HOME's protected directories even when WithRoot points
	// somewhere else entirely.
	envHome, err := resolveRoot("")
	if err != nil {
		return nil, err
	}

	worktreeDir := filepath.Join(root, "worktrees")
	if err := ensureDir(worktreeDir, o.logger); err != nil {
		return nil, err
	}

	return &Manager{
		sourceRepo:  sourceRepo,
		root:        root,
		envHome:     envHome,
		worktreeDir: worktreeDir,
		logger:      o.logger,
	}, nil
}

// protectedDirs returns the scenarios/keys directories Create must
// refuse a worktree root to be inside or to contain: those under the
// configured root, and — when it differs — those under the
// environment's own ONRISE_HOME, so a WithRoot override cannot be used
// to dodge the check against the real ONRISE_HOME (see AC12).
func (m *Manager) protectedDirs() []string {
	return []string{
		filepath.Join(m.root, "scenarios"),
		filepath.Join(m.root, "keys"),
		filepath.Join(m.envHome, "scenarios"),
		filepath.Join(m.envHome, "keys"),
	}
}

// Create makes "<root>/worktrees/<runID>" a git worktree on branch
// "onrise/<runID>", checked out from baseRef, and returns the
// 40-character commit baseRef resolved to at call time.
//
// Idempotent: if runID already has a recorded worktree, Create resolves
// baseRef again and compares it to the commit recorded at the first
// Create. An equal commit, with the worktree directory still intact and
// genuinely this run's own worktree of the source repository (see
// verifyWorktreeIdentity), returns the existing commit without running
// `git worktree add` again. A different commit returns an error
// wrapping ErrBaseMismatch and leaves the existing worktree untouched —
// no git command runs in that case either.
//
// Replay-safe: the recorded base is written before `git worktree add`
// runs, so a Create interrupted between the two leaves "record present,
// worktree missing" — a state a later Create call repairs by
// (re-)running `worktree add`, reusing the branch "onrise/<runID>" if
// an earlier, equally interrupted attempt already created it, rather
// than failing on `-b`.
func (m *Manager) Create(ctx context.Context, runID, baseRef string) (string, error) {
	if err := validateRunID(runID); err != nil {
		return "", err
	}
	if err := checkGitVersion(ctx); err != nil {
		return "", err
	}

	// Validate the worktree root itself (<root>/worktrees) and the run
	// directory separately: appending runID to a symlinked worktree
	// root can turn a "contains" relationship (worktrees -> root, which
	// contains scenarios/keys as siblings of runID) into one the
	// run-directory check alone would miss, since <root>/<runID> no
	// longer contains those sibling directories once runID is appended.
	// Both checks run before any git command other than the version
	// probe above.
	protected := m.protectedDirs()
	if err := validateRoot(m.worktreeDir, protected...); err != nil {
		return "", err
	}
	runRoot := filepath.Join(m.worktreeDir, runID)
	if err := validateRoot(runRoot, protected...); err != nil {
		return "", err
	}

	resolved, err := runGit(ctx, m.sourceRepo, "rev-parse", "--verify", baseRef+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("worktree: resolve base ref %s: %w", baseRef, err)
	}
	resolved = strings.TrimSpace(resolved)

	lock := repoLock(m.sourceRepo)
	lock.Lock()
	defer lock.Unlock()

	existing, ok, err := readRecordedBase(m.worktreeDir, runID)
	if err != nil {
		return "", err
	}
	if ok && existing != resolved {
		return "", fmt.Errorf("worktree: run %s has a worktree from %s, requested base resolves to %s: %w", runID, existing, resolved, ErrBaseMismatch)
	}

	if _, err := os.Lstat(runRoot); err == nil {
		// The directory already exists: either an idempotent replay
		// (ok was true and matched above) or a worktree left behind by
		// an interrupted Create that never got as far as writing the
		// record (ok was false). Either way, trust it only once its
		// identity is confirmed.
		if _, err := m.verifyWorktreeIdentity(ctx, runRoot); err != nil {
			return "", err
		}
		if ok {
			// Idempotent replay: the recorded base already matched the
			// requested one (checked above). HEAD may have moved on
			// since — the agent commits inside its own worktree — so
			// idempotency compares only against the recorded base,
			// never the current HEAD (see the package doc comment's
			// state invariants).
			return existing, nil
		}
		// No record yet, but the directory already exists: an
		// interrupted Create that got as far as `worktree add` but no
		// further. Its actual HEAD is the only base available to
		// trust, since nothing was ever recorded.
		head, err := runGit(ctx, runRoot, "rev-parse", "HEAD")
		if err != nil {
			return "", err
		}
		head = strings.TrimSpace(head)
		if head != resolved {
			return "", fmt.Errorf("worktree: run %s's existing worktree HEAD is %s, not the requested base %s: %w", runID, head, resolved, ErrBaseMismatch)
		}
		if err := writeRecordedBase(m.worktreeDir, runID, head); err != nil {
			return "", err
		}
		return head, nil
	} else if !os.IsNotExist(err) {
		return "", fmt.Errorf("worktree: lstat %s: %w", runRoot, err)
	}

	// Fresh create, or repairing a record whose worktree directory is
	// missing: write (or confirm) the record before `worktree add` runs,
	// so an interruption between the two is resumable on retry.
	wroteRecord := false
	if !ok {
		if err := writeRecordedBase(m.worktreeDir, runID, resolved); err != nil {
			return "", err
		}
		wroteRecord = true
	}

	createdBranch, attemptedAdd, err := m.addWorktree(ctx, runID, runRoot, baseRef, resolved)
	if err != nil {
		return m.failCreate(ctx, runID, runRoot, createdBranch, attemptedAdd, wroteRecord, err)
	}

	// Re-validate after the fact: the git CLI gives this package no way
	// to hold a directory handle across `worktree add`'s own filesystem
	// work, so re-check now and roll back if the created paths turned
	// out unsafe in that window (see the package doc comment).
	postProtected := protected
	if postAddExtraProtected != nil {
		postProtected = append(append([]string{}, protected...), postAddExtraProtected()...)
	}
	if err := validateRoot(m.worktreeDir, postProtected...); err != nil {
		return m.failCreate(ctx, runID, runRoot, createdBranch, attemptedAdd, wroteRecord, err)
	}
	if err := validateRoot(runRoot, postProtected...); err != nil {
		return m.failCreate(ctx, runID, runRoot, createdBranch, attemptedAdd, wroteRecord, err)
	}

	head, err := runGit(ctx, runRoot, "rev-parse", "HEAD")
	if err != nil {
		return m.failCreate(ctx, runID, runRoot, createdBranch, attemptedAdd, wroteRecord, err)
	}
	head = strings.TrimSpace(head)
	if head != resolved {
		err := fmt.Errorf("worktree: run %s's newly created worktree HEAD is %s, not the requested base %s", runID, head, resolved)
		return m.failCreate(ctx, runID, runRoot, createdBranch, attemptedAdd, wroteRecord, err)
	}

	return head, nil
}

// worktreeEntry is one block of `git worktree list --porcelain`.
type worktreeEntry struct {
	path     string
	head     string
	branch   string // full ref, e.g. "refs/heads/onrise/run-1"; empty if detached or bare
	detached bool
	bare     bool
	locked   bool
	prunable bool
}

// parseWorktreeList parses `git worktree list --porcelain`'s
// line-oriented output strictly: a record starts at a line beginning
// with "worktree ", its "HEAD "/"branch "/"detached"/"locked"/
// "prunable"/"bare" fields belong to that record until a blank line
// ends it. This is parsed line by line rather than with the -z,
// NUL-terminated form (see containsControlChar's doc comment for why),
// so callers must never hand it a path containing a newline — anything
// this package itself creates is kept line-safe by validateRoot's own
// control-character check; a newline in another registration's path
// can only come from tampering by a process sharing this one's OS
// user, which the package doc comment's threat model already puts out
// of scope, so matching this run's own path and branch here is
// best-effort against that case, not a guarantee.
func parseWorktreeList(output string) []worktreeEntry {
	var entries []worktreeEntry
	var current worktreeEntry
	started := false
	flush := func() {
		if started {
			entries = append(entries, current)
		}
		current = worktreeEntry{}
		started = false
	}
	for _, line := range strings.Split(output, "\n") {
		switch {
		case line == "":
			flush()
		case strings.HasPrefix(line, "worktree "):
			flush()
			current.path = strings.TrimPrefix(line, "worktree ")
			started = true
		case strings.HasPrefix(line, "HEAD "):
			current.head = strings.TrimPrefix(line, "HEAD ")
		case strings.HasPrefix(line, "branch "):
			current.branch = strings.TrimPrefix(line, "branch ")
		case line == "detached":
			current.detached = true
		case line == "bare":
			current.bare = true
		case line == "locked" || strings.HasPrefix(line, "locked "):
			current.locked = true
		case line == "prunable" || strings.HasPrefix(line, "prunable "):
			current.prunable = true
		}
	}
	flush()
	return entries
}

// addWorktree runs `git worktree add` for runID at runRoot checked out
// from baseRef, which the caller has already resolved to resolvedBase.
// It never runs a repository-wide `git worktree prune` (see the
// package doc comment's state invariants): instead it lists existing
// worktrees and, only if runRoot itself is already registered to
// exactly this run's own branch, "onrise/<runID>" — stale from an
// earlier attempt whose directory was later removed outside this
// package, which is the only way Create reaches this function with
// such an entry still present — passes `--force` to overwrite only
// that one entry. A registration at runRoot for anything else (a
// different branch, or a detached checkout) is refused outright,
// before creating anything: `--force` is never used to overwrite a
// registration this call does not recognize as its own. It likewise
// refuses, before creating anything, if branch "onrise/<runID>" is
// checked out at some OTHER path: `--force` must never be used to
// override that safeguard either.
//
// Otherwise it either reuses the existing branch "onrise/<runID>" —
// only if its tip is exactly resolvedBase, checked before any worktree
// is created, so a mismatch leaves nothing behind to roll back — or
// creates it fresh with -b. createdBranch is true only when this call
// itself created the branch (false when it reused one that
// pre-existed), so the caller's rollback can tell whether deleting the
// branch is safe. attempted is true only once this call has actually
// run `git worktree add` (whether that then succeeds or fails) — every
// error returned before that point leaves nothing at runRoot for this
// call to have created, so the caller's rollback must not touch
// runRoot's registration at all in that case: it may belong entirely
// to another run or attempt.
func (m *Manager) addWorktree(ctx context.Context, runID, runRoot, baseRef, resolvedBase string) (createdBranch, attempted bool, err error) {
	branch := "onrise/" + runID
	fullBranchRef := "refs/heads/" + branch

	listing, err := runGit(ctx, m.sourceRepo, "worktree", "list", "--porcelain")
	if err != nil {
		return false, false, err
	}
	// git reports each entry's path in canonical (symlink-resolved)
	// form, so runRoot must be resolved the same way before comparing —
	// otherwise a configured root reached through a symlink (observed
	// in CI: macOS's t.TempDir() under /var/folders, itself a symlink
	// to /private/var/folders) makes this run's own registration look
	// like a different path. runRoot's directory may not exist (the
	// "record present, worktree missing" repair path), so resolve via
	// its deepest existing ancestor rather than requiring it to exist.
	canonicalRunRoot, err := resolveDeepExisting(runRoot)
	if err != nil {
		return false, false, err
	}
	cleanRunRoot := filepath.Clean(canonicalRunRoot)
	ownEntryExists := false
	for _, e := range parseWorktreeList(listing) {
		switch {
		case filepath.Clean(e.path) == cleanRunRoot && e.branch == fullBranchRef:
			ownEntryExists = true
		case filepath.Clean(e.path) == cleanRunRoot:
			return false, false, fmt.Errorf("worktree: %s is already registered as a worktree, but not on branch %s: %w", runRoot, branch, ErrBaseMismatch)
		case e.branch == fullBranchRef:
			return false, false, fmt.Errorf("worktree: branch %s is already checked out at %s: %w", branch, e.path, ErrBaseMismatch)
		}
	}

	tip, verifyErr := runGit(ctx, m.sourceRepo, "rev-parse", "--verify", "--quiet", fullBranchRef)
	if verifyErr == nil {
		tip = strings.TrimSpace(tip)
		if tip != resolvedBase {
			return false, false, fmt.Errorf("worktree: branch %s already exists at %s, not the requested base %s: %w", branch, tip, resolvedBase, ErrBaseMismatch)
		}
		if ownEntryExists {
			if _, err := runGit(ctx, m.sourceRepo, "worktree", "add", "--force", runRoot, branch); err != nil {
				return false, true, err
			}
			return false, true, nil
		}
		if _, err := runGit(ctx, m.sourceRepo, "worktree", "add", runRoot, branch); err != nil {
			return false, true, err
		}
		return false, true, nil
	}

	if ownEntryExists {
		if _, err := runGit(ctx, m.sourceRepo, "worktree", "add", "--force", runRoot, "-b", branch, baseRef); err != nil {
			return true, true, err
		}
		return true, true, nil
	}
	if _, err := runGit(ctx, m.sourceRepo, "worktree", "add", runRoot, "-b", branch, baseRef); err != nil {
		return true, true, err
	}
	return true, true, nil
}

// failCreate rolls back what this Create call created and returns
// cause, combined with the rollback's own error if that also failed.
func (m *Manager) failCreate(ctx context.Context, runID, runRoot string, createdBranch, attemptedAdd, wroteRecord bool, cause error) (string, error) {
	if rbErr := m.rollbackCreate(ctx, runID, runRoot, createdBranch, attemptedAdd, wroteRecord); rbErr != nil {
		return "", fmt.Errorf("%w (rollback also failed: %v)", cause, rbErr)
	}
	return "", cause
}

// rollbackCreate undoes what this specific Create call did: if it ever
// actually ran `git worktree add` (attemptedAdd), it removes whatever
// ended up registered at runRoot; it deletes the branch only if this
// call created it (createdBranch), and removes the recorded base only
// if this call wrote it (wroteRecord) — never a branch, admin entry or
// record that pre-dated the call, since that state may belong to
// another still-valid attempt (see the package doc comment's state
// invariants). When attemptedAdd is false, addWorktree refused before
// creating anything, so rollbackCreate does not touch runRoot's
// registration at all: whatever is there belongs entirely to something
// else. If `worktree remove` itself fails, rollbackCreate does not
// fall back to a repository-wide `worktree prune` — that would drop
// every other run's stale administrative entry too, not only this
// one's; the error is returned instead, and the next Create for this
// runID repairs the leftover entry via addWorktree's own targeted
// handling.
func (m *Manager) rollbackCreate(ctx context.Context, runID, runRoot string, createdBranch, attemptedAdd, wroteRecord bool) error {
	var rollbackErr error
	if attemptedAdd {
		if _, err := runGit(ctx, m.sourceRepo, "worktree", "remove", "--force", runRoot); err != nil {
			rollbackErr = fmt.Errorf("remove worktree %s during rollback: %w", runRoot, err)
		}
	}
	if createdBranch {
		_, _ = runGit(ctx, m.sourceRepo, "branch", "-D", "onrise/"+runID)
	}
	if wroteRecord {
		_ = removeRecordedBase(m.worktreeDir, runID)
	}
	return rollbackErr
}

// Status reports runID's worktree state: StatusMissing if it was never
// created or its directory is gone, else the parsed result of
// `git status --porcelain=v1 -z` run inside it.
func (m *Manager) Status(ctx context.Context, runID string) (StatusInfo, error) {
	if err := validateRunID(runID); err != nil {
		return StatusInfo{}, err
	}
	if err := checkGitVersion(ctx); err != nil {
		return StatusInfo{}, err
	}

	runRoot := filepath.Join(m.worktreeDir, runID)
	if _, err := os.Stat(runRoot); err != nil {
		if os.IsNotExist(err) {
			return StatusInfo{Status: StatusMissing}, nil
		}
		return StatusInfo{}, fmt.Errorf("worktree: stat %s: %w", runRoot, err)
	}

	out, err := runGit(ctx, runRoot, "status", "--porcelain=v1", "-z")
	if err != nil {
		return StatusInfo{}, err
	}

	changed, untracked := parsePorcelain(out)
	status := StatusClean
	if len(changed) > 0 || len(untracked) > 0 {
		status = StatusDirty
	}
	return StatusInfo{Status: status, Changed: changed, Untracked: untracked}, nil
}

// Reset runs `git reset --hard <base>` then `git clean -ffdx` inside
// runID's worktree, where <base> is the commit Create recorded for
// runID. Afterward Status(ctx, runID) reports StatusClean and the
// worktree's HEAD equals that base commit. Returns an error, running no
// git command, if runID has no recorded worktree, the recorded base is
// not a valid commit SHA, or the run directory is not genuinely this
// run's own worktree of the source repository (see
// verifyWorktreeIdentity) — for example because it has been replaced by
// a symlink.
func (m *Manager) Reset(ctx context.Context, runID string) error {
	if err := validateRunID(runID); err != nil {
		return err
	}
	if err := checkGitVersion(ctx); err != nil {
		return err
	}

	base, ok, err := readRecordedBase(m.worktreeDir, runID)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("worktree: run %s has no recorded worktree to reset", runID)
	}

	runRoot := filepath.Join(m.worktreeDir, runID)
	resolvedRunRoot, err := m.verifyWorktreeIdentity(ctx, runRoot)
	if err != nil {
		return err
	}

	// Narrow (not close — see the package doc comment) the window
	// between the identity check and the destructive commands: re-check
	// the resolved path is still a real directory immediately before
	// running them, and run them against that resolved path rather than
	// re-resolving runRoot a second time.
	info, err := os.Lstat(resolvedRunRoot)
	if err != nil {
		return fmt.Errorf("worktree: lstat %s: %w", resolvedRunRoot, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("worktree: %s is a symlink: %w", resolvedRunRoot, ErrWorktreeReplaced)
	}

	if _, err := runGit(ctx, resolvedRunRoot, "reset", "--hard", base); err != nil {
		return err
	}
	if _, err := runGit(ctx, resolvedRunRoot, "clean", "-ffdx"); err != nil {
		return err
	}
	return nil
}

// Remove deletes "<root>/worktrees/<runID>" (os.RemoveAll) and its
// recorded-base metadata, then runs `git -C sourceRepo worktree prune`.
// A runID with no recorded worktree, or whose directory is already gone,
// is not an error: Remove still runs `worktree prune` and returns nil.
// If the directory exists but is a symlink, or is not genuinely this
// run's own worktree of the source repository, Remove returns an error
// without deleting anything (see verifyWorktreeIdentity).
func (m *Manager) Remove(ctx context.Context, runID string) error {
	if err := validateRunID(runID); err != nil {
		return err
	}
	if err := checkGitVersion(ctx); err != nil {
		return err
	}

	runRoot := filepath.Join(m.worktreeDir, runID)
	if _, err := os.Lstat(runRoot); err == nil {
		resolvedRunRoot, err := m.verifyWorktreeIdentity(ctx, runRoot)
		if err != nil {
			return err
		}

		// Narrow (not close — see the package doc comment) the window
		// between the identity check and os.RemoveAll: re-check the
		// resolved path is still a real directory immediately before
		// removing it, and remove that resolved path rather than
		// re-resolving runRoot a second time.
		info, err := os.Lstat(resolvedRunRoot)
		if err != nil {
			return fmt.Errorf("worktree: lstat %s: %w", resolvedRunRoot, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("worktree: %s is a symlink: %w", resolvedRunRoot, ErrWorktreeReplaced)
		}
		if err := os.RemoveAll(resolvedRunRoot); err != nil {
			return fmt.Errorf("worktree: remove %s: %w", resolvedRunRoot, err)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("worktree: lstat %s: %w", runRoot, err)
	}

	if err := removeRecordedBase(m.worktreeDir, runID); err != nil {
		return err
	}

	if _, err := runGit(ctx, m.sourceRepo, "worktree", "prune"); err != nil {
		return err
	}
	return nil
}

// parsePorcelain splits `git status --porcelain=v1 -z` output on its
// NUL record separator. Each record at least 3 bytes long has its XY
// status code in the first two bytes and its path starting at byte 3
// (porcelain v1's fixed-width "XY path" prefix); a record shorter than
// that is malformed or truncated and is skipped rather than indexed
// into. "??" records are untracked; every other record is a changed
// tracked file, reported under its path field — which for a rename or
// copy (X or Y == 'R' or 'C') is the new path, per git-status(1)'s -z
// format: "the field order is reversed... so that the paths are always
// in the same [position as non-rename entries]". A rename/copy record
// is followed by exactly one extra NUL-terminated field holding the
// original path, which is consumed here and discarded rather than
// mistaken for a following "XY path" record.
func parsePorcelain(output string) (changed, untracked []string) {
	records := strings.Split(output, "\x00")
	for i := 0; i < len(records); i++ {
		record := records[i]
		if len(record) < 3 {
			continue
		}
		code := record[:2]
		path := record[3:]
		if code == "??" {
			untracked = append(untracked, path)
			continue
		}
		changed = append(changed, path)
		if code[0] == 'R' || code[0] == 'C' || code[1] == 'R' || code[1] == 'C' {
			i++ // consume and discard the rename/copy's original-path field
		}
	}
	return changed, untracked
}
