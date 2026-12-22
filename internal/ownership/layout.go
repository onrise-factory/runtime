//go:build linux || darwin

package ownership

import (
	"errors"
	"path/filepath"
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
