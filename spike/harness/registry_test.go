package harness

import (
	"context"
	"testing"
)

type noopEngine struct{}

func (noopEngine) Start(context.Context, *Env, RunSpec) error            { return nil }
func (noopEngine) Resume(context.Context, *Env, RunSpec) error           { return nil }
func (noopEngine) Approve(context.Context, *Env, ApprovalDecision) error { return nil }
func (noopEngine) Cancel(context.Context, *Env, RunSpec) error           { return nil }

func TestLookup_UnknownName_ReturnsFalse(t *testing.T) {
	_, ok := Lookup("does-not-exist")
	if ok {
		t.Errorf("Lookup(unknown) ok = true, want false")
	}
}

func TestRegister_ThenLookup_ReturnsSameConstructor(t *testing.T) {
	Register("test-noop", func() Engine { return noopEngine{} })

	got, ok := Lookup("test-noop")
	if !ok {
		t.Fatalf("Lookup(test-noop) ok = false, want true")
	}
	if _, isNoop := got.(noopEngine); !isNoop {
		t.Errorf("Lookup(test-noop) = %T, want noopEngine", got)
	}
}
