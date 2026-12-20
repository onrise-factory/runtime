package ledger

import (
	"fmt"
	"os"
	"path/filepath"
)

// resolveHome returns the ONRISE_HOME directory NewWriter should use: dir
// if non-empty (WithHome), else $ONRISE_HOME if set and non-empty, else
// "<os.UserHomeDir()>/.onrise" — the same precedence
// internal/signer/file's resolveHome uses.
func resolveHome(dir string) (string, error) {
	if dir != "" {
		return dir, nil
	}
	if env := os.Getenv("ONRISE_HOME"); env != "" {
		return env, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("ledger: resolve home directory: %w", err)
	}
	return filepath.Join(home, ".onrise"), nil
}
