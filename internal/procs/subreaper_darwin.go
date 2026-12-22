//go:build darwin

package procs

// becomeChildSubreaper is a no-op on Darwin: XNU has no equivalent to
// Linux's PR_SET_CHILD_SUBREAPER, so this platform's launch parent never
// becomes one. See reapAdoptedDescendants for the matching no-op this
// pairs with, and the package doc comment for the resulting, deliberate
// platform difference.
func becomeChildSubreaper() error { return nil }
