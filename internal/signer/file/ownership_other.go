//go:build !unix

package file

import "os"

// defaultOwnerCheckFromFile is a no-op on any GOOS outside the unix
// build tag: ownership cannot be determined here, so the check is
// skipped by returning ok=false (reviewed, not tested, per the issue's
// "otherwise by review").
func defaultOwnerCheckFromFile(*os.File) (int, bool, error) {
	return 0, false, nil
}
