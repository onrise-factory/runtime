//go:build linux || darwin

package ownership

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// AttemptsSubdir is the directory, relative to the runtime's home, where
// each attempt's ownership evidence lives: AttemptDir joins it with the
// attempt's own ID. Shared by every caller that mints or reads an
// attempt's record, so they agree on one layout without duplicating it.
const AttemptsSubdir = "attempts"

// LaunchesSubdir, under one attempt's own AttemptDir, holds that
// attempt's individual launches: see LaunchDir.
const LaunchesSubdir = "launches"

// AttemptDir returns the directory holding attempt's own ownership
// state under home (an ONRISE_HOME-shaped directory): today, only the
// durable generation GenerationFile persists. It does not create the
// directory; a caller that needs it to exist calls os.MkdirAll itself.
func AttemptDir(home, attempt string) string {
	return filepath.Join(home, AttemptsSubdir, "a-"+hex.EncodeToString([]byte(attempt)))
}

// validAttemptID limits caller-supplied IDs to portable, printable tokens.
// Encoding them in AttemptDir also keeps differently cased IDs distinct on macOS.
func validAttemptID(attempt string) bool {
	if attempt == "" || len(attempt) > 100 {
		return false
	}
	for _, c := range attempt {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' {
			continue
		}
		return false
	}
	return true
}

// GenerationFile is the one file, under AttemptDir, holding the
// generation minted once for attempt's whole lifetime and read back by
// every later launch, matching the engine's own bindManagedAttempt.
func GenerationFile(home, attempt string) string {
	return filepath.Join(AttemptDir(home, attempt), "generation")
}

// LaunchID derives the identifier for one launch of attempt's stepID:
// LaunchDir's own base component, deterministic so a restart of the
// same step reuses the same directory rather than minting a new one.
func LaunchID(attempt, stepID string) (string, error) {
	if !validAttemptID(attempt) || stepID == "" || len(stepID) > 126 || strings.ContainsAny(stepID, "\x00\r\n") {
		return "", errors.New("ownership: invalid attempt or step id")
	}
	return "l-" + hex.EncodeToString([]byte(stepID)), nil
}

// LaunchDir returns the ownership directory for one launch of attempt's
// stepID: reusing AttemptDir directly across launches of a multi-stage
// attempt would collide with Reserve's refusal of a prior terminal
// record, so every stage of an attempt gets its own distinct directory,
// while a retried launch of the *same* stage (a restart) is handed the
// identical directory back. It does not create the directory.
func LaunchDir(home, attempt, stepID string) (string, error) {
	id, err := LaunchID(attempt, stepID)
	if err != nil {
		return "", err
	}
	return filepath.Join(AttemptDir(home, attempt), LaunchesSubdir, id), nil
}

// BindGeneration durably mints attempt's own generation, once, the
// first time it is called for that attempt, and returns the same
// value on every later call -- Factory #100 Gate 2's own requirement
// that a managed attempt's engine-side binding and its later real host
// launch agree on one generation, never two independently minted
// ones. The file is created with O_EXCL (via ReserveGeneration) so two
// racing first callers for the same brand-new attempt still agree on
// exactly one generation.
func BindGeneration(home, attempt string) (uint64, error) {
	generation, _, err := ReserveGeneration(home, attempt)
	return generation, err
}

// ReserveGeneration is BindGeneration's own protocol, plus the one
// signal a caller that must tell a brand-new attempt apart from a
// restart or a replay cannot get any other way: fresh is true only for
// the single call, across every process that ever asks, that itself
// published attempt's GenerationFile. Every later call -- another
// process, a crash-then-retry, or simply calling twice in the same
// process -- finds the file already there and reports fresh=false,
// even though it returns the identical value.
//
// The value is minted and fsynced into a private temp file, published
// at path only by linking that complete file in, so path never holds a
// partial or unsynced value and a failed mint never removes an
// already-published path. A racing loser's Link fails with ErrExist
// and reads back the winner's value instead of minting its own.
func ReserveGeneration(home, attempt string) (generation uint64, fresh bool, err error) {
	if !validAttemptID(attempt) {
		return 0, false, errors.New("ownership: invalid attempt id")
	}
	dir := AttemptDir(home, attempt)
	if err := EnsureDir(home, dir); err != nil {
		return 0, false, fmt.Errorf("ownership: prepare attempt directory: %w", err)
	}
	path := GenerationFile(home, attempt)

	minted, genErr := newGeneration()
	if genErr != nil {
		return 0, false, fmt.Errorf("ownership: mint generation: %w", genErr)
	}
	tmp, err := os.CreateTemp(dir, "generation.tmp-*") //nolint:gosec // runtime-owned ownership directory, never agent input
	if err != nil {
		return 0, false, fmt.Errorf("ownership: create generation marker: %w", err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, writeErr := tmp.WriteString(strconv.FormatUint(minted, 10)); writeErr != nil {
		_ = tmp.Close()
		return 0, false, fmt.Errorf("ownership: persist generation: %w", writeErr)
	}
	if syncErr := tmp.Sync(); syncErr != nil {
		_ = tmp.Close()
		return 0, false, fmt.Errorf("ownership: sync generation: %w", syncErr)
	}
	if closeErr := tmp.Close(); closeErr != nil {
		return 0, false, fmt.Errorf("ownership: persist generation: %w", closeErr)
	}

	if linkErr := os.Link(tmp.Name(), path); linkErr != nil {
		if !errors.Is(linkErr, os.ErrExist) {
			return 0, false, fmt.Errorf("ownership: publish generation marker: %w", linkErr)
		}
		data, readErr := os.ReadFile(path) //nolint:gosec // runtime-owned ownership directory, never agent input
		if readErr != nil {
			return 0, false, fmt.Errorf("ownership: read generation: %w", readErr)
		}
		// Retry the directory sync: a prior mint can have published this
		// marker but still failed it.
		if syncErr := syncDirFunc(dir); syncErr != nil {
			return 0, false, fmt.Errorf("ownership: sync attempt directory: %w", syncErr)
		}
		won, parseErr := strconv.ParseUint(strings.TrimSpace(string(data)), 10, 64)
		if parseErr != nil || won == 0 {
			return 0, false, fmt.Errorf("ownership: corrupt generation file %s", path)
		}
		return won, false, nil
	}
	if syncErr := syncDirFunc(dir); syncErr != nil {
		return 0, false, fmt.Errorf("ownership: sync attempt directory: %w", syncErr)
	}
	return minted, true, nil
}

// EnsureDir is os.MkdirAll(dir, 0o700), plus guarding every directory
// level between home (assumed already durable) and dir, inclusive, against
// a symlink -- both before and after creation, so a level an attacker
// replaces mid-call is still caught -- and fsyncing every one of those
// levels once created. It resyncs every level on every call, never
// skipping one just because the directory already exists: a retry that
// only synced newly-created directories would silently skip retrying
// that confirmation forever. Exported so every caller that must create a
// trusted path under home before authorizing anything there -- the
// host executor's own per-launch directory included -- shares this one
// audited implementation instead of its own ad hoc MkdirAll.
func EnsureDir(home, dir string) error {
	if err := rejectSymlinkChain(home, dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil { //nolint:gosec // runtime-owned ownership directory, never agent input
		return err
	}
	if err := rejectSymlinkChain(home, dir); err != nil {
		return err
	}
	for cur := dir; cur != home; {
		parent := filepath.Dir(cur)
		if err := syncDirFunc(parent); err != nil {
			return err
		}
		if parent == cur {
			break
		}
		cur = parent
	}
	return nil
}

// rejectSymlinkChain calls rejectSymlink for dir and every directory
// level above it up to and including home.
func rejectSymlinkChain(home, dir string) error {
	for cur := dir; ; {
		if err := rejectSymlink(cur); err != nil {
			return err
		}
		if cur == home {
			return nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return nil
		}
		cur = parent
	}
}

func rejectSymlink(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("ownership: symlink in attempt path: %s", path)
	}
	return nil
}

// syncDirFunc is syncDir, indirected so a test can deterministically
// inject a sync failure for a chosen directory.
var syncDirFunc = syncDir

// syncDir fsyncs dir itself, so a directory entry created in it (the
// generation marker's O_CREAT|O_EXCL-equivalent link above) is as
// durable against a crash as the file's own fsynced contents.
func syncDir(dir string) error {
	d, err := os.Open(dir) //nolint:gosec // runtime-owned ownership directory, never agent input
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return d.Sync()
}

// newGeneration mints an unpredictable, non-zero generation value: 0 is
// reserved by valid(Record) to mean "no generation", so a 1-in-2^64
// collision there is retried rather than ever minted. The high bit is
// masked off because the engine's own attempts table binds generation
// through its SQLite driver as a signed int64, which rejects a value
// with that bit set outright.
func newGeneration() (uint64, error) {
	for {
		var buf [8]byte
		if _, err := rand.Read(buf[:]); err != nil {
			return 0, fmt.Errorf("ownership: read random generation: %w", err)
		}
		if generation := binary.BigEndian.Uint64(buf[:]) & math.MaxInt64; generation != 0 {
			return generation, nil
		}
	}
}
