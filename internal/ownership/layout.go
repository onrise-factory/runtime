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

// GenerationFile is the one file, under AttemptDir, holding the
// generation minted once for attempt's whole lifetime and read back by
// every later launch, matching the engine's own bindManagedAttempt.
func GenerationFile(home, attempt string) string {
	return filepath.Join(AttemptDir(home, attempt), "generation")
}

// LaunchID derives the identifier for one launch of attempt's stepID:
// LaunchDir's own base component and what a caller sets Record.Attempt
// to, shared so host.Executor and pipeline.Recover never derive two
// different paths for what is really one launch.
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

// LaunchDir returns the ownership directory for one launch of attempt's
// stepID: reusing AttemptDir directly across launches of a multi-stage
// attempt would collide with Reserve's refusal of a prior terminal
// record. It does not create the directory.
func LaunchDir(home, attempt, stepID string) (string, error) {
	id, err := LaunchID(attempt, stepID)
	if err != nil {
		return "", err
	}
	return filepath.Join(AttemptDir(home, attempt), LaunchesSubdir, id), nil
}
