//go:build darwin

package procs

import "context"

// reapAdoptedDescendants is a no-op on Darwin: becomeChildSubreaper
// never marks this process as a subreaper there, so nothing is ever
// reparented here to find. See that function and the package doc
// comment for the resulting, deliberate platform difference.
func reapAdoptedDescendants(context.Context) error { return nil }
