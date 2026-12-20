package fs

import (
	"errors"
	"testing"
)

func TestValidateKey_RejectsTraversalAndAbsolute(t *testing.T) {
	invalid := []string{"", "/abs", "a/../b", "../a", "a/..", ".."}
	for _, key := range invalid {
		if err := validateKey(key); err == nil || !errors.Is(err, ErrInvalidKey) {
			t.Errorf("validateKey(%q) = %v, want errors.Is(err, ErrInvalidKey)", key, err)
		}
	}

	valid := []string{"a", "a/b/c"}
	for _, key := range valid {
		if err := validateKey(key); err != nil {
			t.Errorf("validateKey(%q) = %v, want nil", key, err)
		}
	}
}
