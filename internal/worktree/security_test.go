package worktree

import (
	"errors"
	"testing"
)

func TestValidateRunID_Table(t *testing.T) {
	cases := []struct {
		name    string
		runID   string
		wantErr bool
	}{
		{"simple", "run-1", false},
		{"single-char", "a", false},
		{"mixed-charset", "abc_123.x", false},
		{"empty", "", true},
		{"parent-traversal", "../x", true},
		{"path-separator", "a/b", true},
		{"leading-dot", ".hidden", true},
		{"embedded-dotdot", "a..b", true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateRunID(tc.runID)
			if tc.wantErr {
				if !errors.Is(err, ErrInvalidRunID) {
					t.Errorf("validateRunID(%q) = %v, want errors.Is(err, ErrInvalidRunID)", tc.runID, err)
				}
				return
			}
			if err != nil {
				t.Errorf("validateRunID(%q) = %v, want nil", tc.runID, err)
			}
		})
	}
}
