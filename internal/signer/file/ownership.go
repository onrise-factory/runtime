package file

import (
	"fmt"
	"os"
)

// OwnerMismatchError reports that a key file is owned by a uid other
// than the current process's effective uid.
type OwnerMismatchError struct {
	Path string
	UID  int
}

// Error returns "signer: key file <path> is owned by uid <N>, not the
// current user".
func (e *OwnerMismatchError) Error() string {
	return fmt.Sprintf("signer: key file %s is owned by uid %d, not the current user", e.Path, e.UID)
}

// checkOwner reports an *OwnerMismatchError if the key file's owner can
// be determined and differs from the current effective uid. When
// ownerCheck is set (WithOwnerCheck), it is called with displayPath
// instead of the platform default, which otherwise reads the owner
// from f's already-open file descriptor: a test-injected check has no
// file descriptor of its own to read from, only the path. ok=false
// (the default on any non-unix GOOS) means ownership cannot be
// determined here, and the check is skipped rather than failed.
func checkOwner(f *os.File, displayPath string, ownerCheck OwnerCheckFunc) error {
	var (
		uid int
		ok  bool
		err error
	)
	if ownerCheck != nil {
		uid, ok, err = ownerCheck(displayPath)
	} else {
		uid, ok, err = defaultOwnerCheckFromFile(f)
	}
	if err != nil {
		return fmt.Errorf("signer: check owner of %s: %w", displayPath, err)
	}
	if !ok {
		return nil
	}
	if uid != os.Geteuid() {
		return &OwnerMismatchError{Path: displayPath, UID: uid}
	}
	return nil
}
