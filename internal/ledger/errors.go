package ledger

import "fmt"

// ValidationError reports that an assembled Statement failed validation:
// either the CSFS evidence schema's $defs/statement rejected it, or Build
// itself rejected a structural problem the schema cannot express (a
// duplicate check name). Pointer is the JSON Pointer to the failing value
// (e.g. "/predicate/cost"), in the same form the csfs module's own
// ajv-style instance paths use.
type ValidationError struct {
	Pointer string
	Err     error
}

// Error returns "ledger: invalid statement at <pointer>: <reason>".
func (e *ValidationError) Error() string {
	return fmt.Sprintf("ledger: invalid statement at %s: %v", e.Pointer, e.Err)
}

// Unwrap returns the underlying schema or structural error.
func (e *ValidationError) Unwrap() error { return e.Err }
