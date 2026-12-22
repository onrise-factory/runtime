//go:build linux || darwin

package ownership

import (
	"crypto/rand"
	"encoding/binary"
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
	return filepath.Join(home, AttemptsSubdir, attempt)
}

// GenerationFile is the one file, directly under AttemptDir, holding the
// generation minted for attempt's whole lifetime: callers mint it once
// (the first launch) and every later launch of the same attempt reads it
// back, so one generation value identifies the attempt consistently
// across however many times it launches and across restarts, exactly
// what the engine's own binding (bindManagedAttempt) also records.
func GenerationFile(home, attempt string) string {
	return filepath.Join(AttemptDir(home, attempt), "generation")
}

// LaunchID derives the identifier for one launch of attempt's stepID:
// LaunchDir's own base component, and what a caller must then set
// Record.Attempt to for that launch's permit (begin's own invariant:
// Record.Attempt must equal the directory's base component). Shared by
// every caller that mints or recovers a launch, so host.Executor (which
// mints it) and pipeline.Recover (which must find the exact same
// directory again from the same attempt and StepID alone) never derive
// two different paths for what is really one launch.
func LaunchID(attempt, stepID string) (string, error) {
	if attempt == "" || stepID == "" || strings.ContainsAny(attempt+stepID, "\x00\r\n") {
		return "", errors.New("ownership: invalid attempt or step id")
	}
	id := attempt + "#" + strings.ReplaceAll(stepID, "/", "_")
	if id != filepath.Base(id) || id == "." || id == ".." {
		return "", errors.New("ownership: invalid launch id")
	}
	return id, nil
}

// LaunchDir returns the ownership directory for one specific launch of
// attempt's stepID. An attempt with more than one stage launches more
// than once under the same AttemptID -- reusing AttemptDir directly
// across those launches would collide, since ownership.Reserve refuses
// a directory that already holds a prior launch's terminal record. It
// does not create the directory.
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
// ones. It targets the same GenerationFile host.Executor's own launch
// path mints and reads (host's own attemptGeneration), so the two
// packages' independent callers still agree on one value without
// either reaching into the other's package. The file is created with
// O_EXCL so two racing first callers for the same brand-new attempt
// still agree on exactly one generation: the loser's O_EXCL fails and
// it reads back whatever the winner wrote instead of minting its own.
// The file, then its parent directory, are fsynced before this mint is
// ever handed back: close alone is not enough for a value callers bind
// other durable state to -- an unsynced file can lose its contents on
// a crash, and even a synced file's O_CREAT|O_EXCL directory entry can
// still vanish if the directory itself is never synced, letting a
// later restart see no marker and mint a second, different
// generation over evidence that already exists (the same crash
// matching host's own attemptGeneration guards against).
func BindGeneration(home, attempt string) (uint64, error) {
	generation, _, err := ReserveGeneration(home, attempt)
	return generation, err
}

// ReserveGeneration is BindGeneration's own protocol (mint once via
// O_EXCL, fsync file then directory, read back on a later call for the
// same attempt), plus the one signal callers that must tell a brand-new
// attempt apart from a restart or a replay cannot get any other way:
// fresh is true only for the single call, across every process that
// ever asks, that itself created attempt's GenerationFile. Every later
// call -- another process, a crash-then-retry, or simply calling twice
// in the same process -- finds the file already there and reports
// fresh=false, even though it returns the identical value. A readable,
// well-formed generation file is not, by itself, proof that this call
// is the one that just reserved it: only fresh answers that, and a
// caller that needs positive proof of a never-before-admitted attempt
// (Factory #100 Gate 2) must check it instead of inferring newness from
// the file's mere existence or writability.
func ReserveGeneration(home, attempt string) (generation uint64, fresh bool, err error) {
	dir := AttemptDir(home, attempt)
	if err := ensureGenerationDir(home, dir); err != nil {
		return 0, false, fmt.Errorf("ownership: prepare attempt directory: %w", err)
	}
	path := GenerationFile(home, attempt)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:gosec // runtime-owned ownership directory, never agent input
	if err == nil {
		generation, genErr := newGeneration()
		if genErr != nil {
			_ = f.Close()
			_ = os.Remove(path)
			return 0, false, fmt.Errorf("ownership: mint generation: %w", genErr)
		}
		if _, writeErr := f.WriteString(strconv.FormatUint(generation, 10)); writeErr != nil {
			_ = f.Close()
			_ = os.Remove(path)
			return 0, false, fmt.Errorf("ownership: persist generation: %w", writeErr)
		}
		if syncErr := f.Sync(); syncErr != nil {
			_ = f.Close()
			_ = os.Remove(path)
			return 0, false, fmt.Errorf("ownership: sync generation: %w", syncErr)
		}
		if closeErr := f.Close(); closeErr != nil {
			_ = os.Remove(path)
			return 0, false, fmt.Errorf("ownership: persist generation: %w", closeErr)
		}
		if syncErr := syncDirFunc(dir); syncErr != nil {
			return 0, false, fmt.Errorf("ownership: sync attempt directory: %w", syncErr)
		}
		return generation, true, nil
	}
	if !os.IsExist(err) {
		return 0, false, fmt.Errorf("ownership: open generation file: %w", err)
	}
	data, readErr := os.ReadFile(path) //nolint:gosec // runtime-owned ownership directory, never agent input
	if readErr != nil {
		return 0, false, fmt.Errorf("ownership: read generation: %w", readErr)
	}
	generation, parseErr := strconv.ParseUint(strings.TrimSpace(string(data)), 10, 64)
	if parseErr != nil || generation == 0 {
		return 0, false, fmt.Errorf("ownership: corrupt generation file %s", path)
	}
	// A prior mint can have written this marker but still failed its own
	// directory sync above: retry that sync here rather than let this
	// read silently report success for unconfirmed durability.
	if syncErr := syncDirFunc(dir); syncErr != nil {
		return 0, false, fmt.Errorf("ownership: sync attempt directory: %w", syncErr)
	}
	return generation, false, nil
}

// ensureGenerationDir is os.MkdirAll(dir, 0o700), plus fsyncing every
// directory level between home (assumed already durable) and dir,
// inclusive of dir's own parent. It resyncs every level on every call,
// never skipping one just because the directory already exists:
// MkdirAll itself can have already created a level on an earlier call
// whose return from this exact loop then failed, and a retry that only
// synced newly-created directories would silently skip retrying that
// confirmation forever.
func ensureGenerationDir(home, dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil { //nolint:gosec // runtime-owned ownership directory, never agent input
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

// syncDirFunc is syncDir, indirected so a test can deterministically
// inject a sync failure for a chosen directory -- a real fsync failure
// (ENOSPC, a remounted-read-only volume, a failing block device) is not
// something a unit test can reliably provoke by picking a path.
var syncDirFunc = syncDir

// syncDir fsyncs dir itself, so a directory entry created in it (the
// generation marker's O_CREAT|O_EXCL above) is as durable against a
// crash as the file's own fsynced contents, not only readable until
// the next one.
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
// collision there is retried rather than ever minted.
func newGeneration() (uint64, error) {
	for {
		var buf [8]byte
		if _, err := rand.Read(buf[:]); err != nil {
			return 0, fmt.Errorf("ownership: read random generation: %w", err)
		}
		// Mask off the sign bit: engine_attempts.generation is a SQLite
		// INTEGER column, bound through the driver as a signed int64, so
		// a full 64-bit value with its high bit set fails that bind
		// outright rather than merely losing precision -- confirmed
		// directly by a real pipeline-level test, not by inspection.
		if generation := binary.BigEndian.Uint64(buf[:]) & math.MaxInt64; generation != 0 {
			return generation, nil
		}
	}
}
