package csfs

import "strings"

// Error is one CSFS validation failure, printed by the CLI as
// "<file>: <instancePath>: <message>" (criterion 2). This drops the
// validator's own Keyword segment, which the runtime's required 3-field
// line has no place for.
type Error struct {
	File         string
	InstancePath string
	Message      string
}

func (e Error) String() string {
	return e.File + ": " + e.InstancePath + ": " + e.Message
}

// Errors is this package's error list. A nil or empty Errors means the
// tree is CSFS-valid.
type Errors []Error

func (errs Errors) Error() string {
	lines := make([]string, len(errs))
	for i, e := range errs {
		lines[i] = e.String()
	}
	return strings.Join(lines, "\n")
}

// UnsupportedError is one subset violation, printed as
// "unsupported: <file>: <field>" (criterion 3).
type UnsupportedError struct {
	File  string
	Field string
}

func (e UnsupportedError) String() string {
	return "unsupported: " + e.File + ": " + e.Field
}
