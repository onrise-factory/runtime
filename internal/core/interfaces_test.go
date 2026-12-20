package core

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestStepInput_NoCredentialField(t *testing.T) {
	forbidden := []string{"key", "token", "secret", "credential"}

	typ := reflect.TypeOf(StepInput{})
	for i := 0; i < typ.NumField(); i++ {
		name := strings.ToLower(typ.Field(i).Name)
		for _, bad := range forbidden {
			if strings.Contains(name, bad) {
				t.Errorf("StepInput field %q looks like a credential field (matches %q)", typ.Field(i).Name, bad)
			}
		}
	}
}

func TestStepStatus_TimeoutString(t *testing.T) {
	if string(StepTimeout) != "timeout" {
		t.Fatalf("string(StepTimeout) = %q, want %q", string(StepTimeout), "timeout")
	}
}

func TestStepStatus_TokenLimitAndIdleTimeoutStrings(t *testing.T) {
	if string(StepTokenLimit) != "token_limit" {
		t.Fatalf("string(StepTokenLimit) = %q, want %q", string(StepTokenLimit), "token_limit")
	}
	if string(StepIdleTimeout) != "idle_timeout" {
		t.Fatalf("string(StepIdleTimeout) = %q, want %q", string(StepIdleTimeout), "idle_timeout")
	}
}

func TestSentinelErrors_WrapAndUnwrap(t *testing.T) {
	notFound := fmt.Errorf("get run %q: %w", "run-1", ErrNotFound)
	if !errors.Is(notFound, ErrNotFound) {
		t.Errorf("errors.Is(wrapped ErrNotFound, ErrNotFound) = false, want true")
	}
	if errors.Is(notFound, ErrAlreadyExists) {
		t.Errorf("errors.Is(wrapped ErrNotFound, ErrAlreadyExists) = true, want false")
	}

	alreadyExists := fmt.Errorf("create run %q: %w", "run-1", ErrAlreadyExists)
	if !errors.Is(alreadyExists, ErrAlreadyExists) {
		t.Errorf("errors.Is(wrapped ErrAlreadyExists, ErrAlreadyExists) = false, want true")
	}
	if errors.Is(alreadyExists, ErrNotFound) {
		t.Errorf("errors.Is(wrapped ErrAlreadyExists, ErrNotFound) = true, want false")
	}
}
