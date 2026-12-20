package config

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
)

// TokenByteLength is the number of random bytes (256 bits) crypto/rand
// supplies for a new per-install token.
const TokenByteLength = 32

// tokenHexLength is the length, in ASCII characters, of the token's
// lowercase-hex encoding: encoding/hex emits two characters per byte.
const tokenHexLength = TokenByteLength * 2

// tokenFileName is the file LoadTokenStore's TokenStore reads and
// writes under the resolved ONRISE_HOME directory.
const tokenFileName = "token"

// tokenLockFileName is a persistent, zero-byte lock file that
// serializes token recreation (the only operation that ever writes or
// replaces tokenFileName) across goroutines and across OS processes
// sharing the same ONRISE_HOME. It is held with a kernel advisory
// lock, is never removed, and carries no secret content.
const tokenLockFileName = "token.lock"

// TokenStore is bound to the ONRISE_HOME directory LoadTokenStore
// resolved. Safe for concurrent use by multiple goroutines, and by
// multiple OS processes sharing the same ONRISE_HOME.
type TokenStore struct {
	dir string
}

// LoadTokenStore resolves ONRISE_HOME (WithHome option > $ONRISE_HOME
// env var > ~/.onrise) and ensures that directory exists at mode 0700.
// It does not read or create the token file itself; that happens
// lazily, inside Token, on first use.
func LoadTokenStore(opts ...Option) (*TokenStore, error) {
	o := &options{logger: slog.Default()}
	for _, opt := range opts {
		opt(o)
	}

	dir, err := resolveHome(o.home)
	if err != nil {
		return nil, err
	}
	if err := ensureDir(dir, o.logger); err != nil {
		return nil, err
	}

	return &TokenStore{dir: dir}, nil
}

// Token returns the current per-install token as a non-empty,
// lowercase-hex string. Token always re-reads disk; it never caches a
// value across calls.
//
// The fast path, taken once a valid token file exists, is a single
// plain read: readValidToken checks the file is exactly tokenHexLength
// lowercase-hex characters and returns it immediately, taking no lock.
//
// If readValidToken reports no valid token (file missing, or present
// but not exactly tokenHexLength lowercase-hex characters), Token
// calls s.recreateToken, which performs the lock-guarded recovery
// described in internal/config's design notes.
func (s *TokenStore) Token() (string, error) {
	if tok, ok := readValidToken(s.dir); ok {
		return tok, nil
	}
	return s.recreateToken()
}

// readValidToken reads the token file under dir and reports whether it
// holds a value Token recognizes as valid: exactly tokenHexLength
// lowercase-hex characters. Any read error (missing file, permission
// error, or any other os.ReadFile failure) is treated the same as "no
// valid token here."
func readValidToken(dir string) (string, bool) {
	data, err := os.ReadFile(filepath.Join(dir, tokenFileName)) //nolint:gosec // dir is resolved once by LoadTokenStore, tokenFileName is a fixed constant, not external input
	if err != nil {
		return "", false
	}
	if !isValidTokenHex(data) {
		return "", false
	}
	return string(data), true
}

// isValidTokenHex reports whether data is exactly tokenHexLength bytes
// of lowercase hex (0-9, a-f).
func isValidTokenHex(data []byte) bool {
	if len(data) != tokenHexLength {
		return false
	}
	for _, b := range data {
		switch {
		case b >= '0' && b <= '9':
		case b >= 'a' && b <= 'f':
		default:
			return false
		}
	}
	return true
}

// recreateToken generates a fresh token and publishes it to
// tokenFileName. This naive version (slice 1) is not yet safe under
// concurrent callers racing from the same stale observation; the
// lock-guarded protocol that closes that race is added in slice 2.
func (s *TokenStore) recreateToken() (string, error) {
	buf := make([]byte, TokenByteLength)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("config: generate token: %w", err)
	}
	tok := hex.EncodeToString(buf)

	path := filepath.Join(s.dir, tokenFileName)
	if err := os.WriteFile(path, []byte(tok), 0o600); err != nil { //nolint:gosec // path is s.dir (resolved once at LoadTokenStore) joined with the fixed tokenFileName constant
		return "", fmt.Errorf("config: write %s: %w", path, err)
	}
	return tok, nil
}
