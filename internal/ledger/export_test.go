package ledger

// export_test.go exposes this package's unexported failure-injection
// seams under test-only names. It is itself a _test.go file, so it is
// compiled only by `go test` and never linked into a production
// binary: WithWriteHookForTest and friends never become part of this
// package's public API, even though package ledger_test (the external
// test package most of this package's own tests live in) can call them.

// WithWriteHookForTest is withWriteHook, exposed for this package's own
// tests only.
func WithWriteHookForTest(hook func() error) WriterOption {
	return withWriteHook(hook)
}

// WithCloseHookForTest is withCloseHook, exposed for this package's own
// tests only.
func WithCloseHookForTest(hook func() error) WriterOption {
	return withCloseHook(hook)
}

// WithStatHookForTest is withStatHook, exposed for this package's own
// tests only.
func WithStatHookForTest(hook func() error) WriterOption {
	return withStatHook(hook)
}

// WithRemoveHookForTest is withRemoveHook, exposed for this package's
// own tests only.
func WithRemoveHookForTest(hook func() error) WriterOption {
	return withRemoveHook(hook)
}
