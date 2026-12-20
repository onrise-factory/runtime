package fs

import (
	"errors"
	"fmt"
	"strings"
)

// ErrInvalidKey is wrapped into the error Put, Get and Exists return when
// key contains a ".." path segment or starts with "/".
var ErrInvalidKey = errors.New("invalid blob key")

// validateKey rejects key if it is empty, starts with "/", or any
// "/"-separated segment of it equals "..". It is called first, before
// any filesystem access, by Put, Get and Exists alike.
func validateKey(key string) error {
	if key == "" {
		return fmt.Errorf("blob key is empty: %w", ErrInvalidKey)
	}
	if strings.HasPrefix(key, "/") {
		return fmt.Errorf("blob key %q starts with /: %w", key, ErrInvalidKey)
	}
	for _, segment := range strings.Split(key, "/") {
		if segment == ".." {
			return fmt.Errorf("blob key %q contains a .. segment: %w", key, ErrInvalidKey)
		}
	}
	return nil
}
