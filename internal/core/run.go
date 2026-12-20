package core

import (
	"fmt"
	"time"
)

// RunState is one of the eight states a Run can be in.
type RunState string

const (
	RunQueued          RunState = "queued"
	RunRunning         RunState = "running"
	RunWaitingApproval RunState = "waiting_approval"
	RunBlocked         RunState = "blocked"
	RunNeedsReconcile  RunState = "needs_reconcile"
	RunSucceeded       RunState = "succeeded"
	RunFailed          RunState = "failed"
	RunCancelled       RunState = "cancelled"
)

// RunStates lists all eight valid states, in the order declared above.
func RunStates() []RunState {
	return []RunState{
		RunQueued,
		RunRunning,
		RunWaitingApproval,
		RunBlocked,
		RunNeedsReconcile,
		RunSucceeded,
		RunFailed,
		RunCancelled,
	}
}

// IsTerminal reports whether no transition leaves s (succeeded, failed,
// cancelled).
func (s RunState) IsTerminal() bool {
	switch s {
	case RunSucceeded, RunFailed, RunCancelled:
		return true
	default:
		return false
	}
}

// InvalidTransitionError reports a disallowed run-state change. It names
// both the state the run was in and the state that was requested.
type InvalidTransitionError struct {
	From RunState
	To   RunState
}

// Error returns "core: invalid run state transition: <from> -> <to>".
func (e *InvalidTransitionError) Error() string {
	return fmt.Sprintf("core: invalid run state transition: %s -> %s", e.From, e.To)
}

// transitions holds the fourteen allowed (from, to) pairs per Decision A.
var transitions = map[RunState]map[RunState]bool{
	RunQueued: {
		RunRunning:   true,
		RunCancelled: true,
	},
	RunRunning: {
		RunWaitingApproval: true,
		RunBlocked:         true,
		RunNeedsReconcile:  true,
		RunSucceeded:       true,
		RunFailed:          true,
		RunCancelled:       true,
	},
	RunWaitingApproval: {
		RunRunning:   true,
		RunBlocked:   true,
		RunCancelled: true,
	},
	RunNeedsReconcile: {
		RunRunning:   true,
		RunCancelled: true,
	},
	RunBlocked: {
		RunCancelled: true,
	},
}

// CanTransition reports whether a run may move from 'from' to 'to', per
// Decision A. It returns true for exactly the fourteen pairs in the package
// doc's diagram, and false for every other pair, including from == to.
func CanTransition(from, to RunState) bool {
	return transitions[from][to]
}

// Transition returns to if CanTransition(from, to), else an
// *InvalidTransitionError naming from and to.
func Transition(from, to RunState) (RunState, error) {
	if !CanTransition(from, to) {
		return "", &InvalidTransitionError{From: from, To: to}
	}
	return to, nil
}

// Factory is a loaded software-factory.yaml: its name and the ordered
// stages it runs.
type Factory struct {
	Name   string
	Stages []Stage
}

// Stage is one named group of steps within a Factory.
type Stage struct {
	Name  string
	Steps []Step
}

// Run is one execution of a Factory against one issue.
type Run struct {
	ID        string
	Factory   string
	State     RunState
	CreatedAt time.Time
	// SandboxLevel is the executor.sandbox value this run was created
	// with (0, 1, or 2). StoreTx.CreateRun sets it once; no later
	// method changes it, so it never reflects a config.yaml edit made
	// after the run started.
	SandboxLevel int
	// Version is the optimistic-concurrency version a Store
	// implementation keeps for this run. StoreTx.GetRun returns the
	// run's current Version; StoreTx.UpdateRunState takes the Version
	// the caller last read, and on success the stored run's Version
	// advances by exactly one.
	Version int
}
