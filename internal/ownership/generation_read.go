//go:build linux || darwin

package ownership

import (
	"errors"
	"os"
	"strconv"
	"strings"
)

// ReadGeneration reads attempt's durable generation under home, if
// bound, without ever minting one: unlike BindGeneration/
// ReserveGeneration, it creates no file or directory on any path,
// including not-found. ok is false, with a nil error, when no
// generation has ever been bound -- the caller must treat that as "not
// admitted," never call ReserveGeneration itself to compensate.
func ReadGeneration(home, attempt string) (generation uint64, ok bool, err error) {
	if !validAttemptID(attempt) {
		return 0, false, errors.New("ownership: invalid attempt id")
	}
	data, readErr := os.ReadFile(GenerationFile(home, attempt)) //nolint:gosec // runtime-owned ownership directory, never agent input
	if readErr != nil {
		if os.IsNotExist(readErr) {
			return 0, false, nil
		}
		return 0, false, readErr
	}
	value, parseErr := strconv.ParseUint(strings.TrimSpace(string(data)), 10, 64)
	if parseErr != nil || value == 0 {
		return 0, false, errors.New("ownership: corrupt generation file")
	}
	return value, true, nil
}
