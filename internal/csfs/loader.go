// Package csfs loads a CSFS tree into the runtime's core model, validating
// it with the pinned csfs validator and the runtime's own supported-subset
// rejection on top.
package csfs

import (
	"os"
	"path/filepath"
)

// RootNotFoundError is returned by FindRoot and Load when no
// software-factory.yaml exists at or above the given path.
type RootNotFoundError struct{ Path string }

func (e *RootNotFoundError) Error() string {
	return "no software-factory.yaml at " + e.Path
}

// FindRoot walks up from path to find the directory holding
// software-factory.yaml, mirroring how onrise validate's default "."
// argument is resolved.
func FindRoot(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}

	dir := abs
	for {
		if _, err := os.Stat(filepath.Join(dir, "software-factory.yaml")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", &RootNotFoundError{Path: path}
		}
		dir = parent
	}
}
