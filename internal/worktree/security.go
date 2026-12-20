package worktree

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// ErrInvalidRunID is wrapped into the error every exported method
// returns when runID is empty, contains a path separator or "..", or is
// not a valid single git branch-name component.
var ErrInvalidRunID = errors.New("worktree: invalid run ID")

var runIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// validateRunID rejects runID unless it matches runIDPattern and
// contains no ".." segment. This doubles as git branch-name safety:
// runID becomes the suffix of "onrise/<runID>", and the charset here is
// strictly narrower than git's own ref-name rules.
func validateRunID(runID string) error {
	if !runIDPattern.MatchString(runID) {
		return fmt.Errorf("worktree: run ID %q does not match %s: %w", runID, runIDPattern.String(), ErrInvalidRunID)
	}
	if strings.Contains(runID, "..") {
		return fmt.Errorf("worktree: run ID %q contains \"..\": %w", runID, ErrInvalidRunID)
	}
	return nil
}
