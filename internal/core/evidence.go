package core

import "time"

// CheckAttempt is one run of one CSFS check or holdout scenario against an
// attempt.
type CheckAttempt struct {
	Name      string
	Attempt   AttemptID
	Passed    bool
	StartedAt time.Time
	EndedAt   time.Time
}

// Evidence is one entry in a run's evidence ledger.
type Evidence struct {
	RunID     string
	Seq       int
	Kind      string
	CreatedAt time.Time
}
