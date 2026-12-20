package ledger

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// ErrExists is returned by Writer.Write when a record already exists at
// the target <seq>.dsse.json path. It wraps fs.ErrExist so
// errors.Is(err, fs.ErrExist) reports true.
var ErrExists = fmt.Errorf("ledger: evidence record already written for this seq: %w", fs.ErrExist)

// Writer writes evidence envelopes append-only under
// ONRISE_HOME/evidence/<run>/<seq>.dsse.json.
type Writer struct {
	home string
}

// writerConfig holds NewWriter's configuration, built up by
// WriterOption functions.
type writerConfig struct {
	home string
}

// WriterOption configures NewWriter.
type WriterOption func(*writerConfig)

// WithHome overrides ONRISE_HOME resolution; when set, NewWriter never
// reads the ONRISE_HOME env var or os.UserHomeDir. Tests use this
// instead of t.Setenv so they can run without mutating process-wide
// state.
func WithHome(dir string) WriterOption {
	return func(c *writerConfig) { c.home = dir }
}

// NewWriter resolves ONRISE_HOME with the same precedence
// internal/signer/file's resolveHome uses: WithHome override, then
// $ONRISE_HOME, then "<os.UserHomeDir()>/.onrise".
func NewWriter(opts ...WriterOption) (*Writer, error) {
	cfg := &writerConfig{}
	for _, opt := range opts {
		opt(cfg)
	}
	home, err := resolveHome(cfg.home)
	if err != nil {
		return nil, err
	}
	return &Writer{home: home}, nil
}

// Write writes env to
// <ONRISE_HOME>/evidence/<runID>/<seq>.dsse.json, refusing to overwrite
// a file that already exists at that path (os.O_EXCL guarantees this at
// the syscall level, so a conflicting call never truncates or alters
// the existing file), and returns the hex SHA-256 digest of the exact
// bytes written — the value a later record's Input.Supersedes should
// carry if it corrects this one.
func (w *Writer) Write(runID string, seq int, env Envelope) (digestHex string, err error) {
	dir := filepath.Join(w.home, "evidence", runID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("ledger: create evidence directory %s: %w", dir, err)
	}

	data, err := json.Marshal(env)
	if err != nil {
		return "", fmt.Errorf("ledger: marshal envelope: %w", err)
	}

	path := filepath.Join(dir, fmt.Sprintf("%d.dsse.json", seq))
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // path is built from the run ID and seq this package's own caller supplies, under a resolved ONRISE_HOME, and O_EXCL refuses to follow or replace an existing entry
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			return "", fmt.Errorf("ledger: %s: %w", path, ErrExists)
		}
		return "", fmt.Errorf("ledger: create %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()

	if _, err := f.Write(data); err != nil {
		return "", fmt.Errorf("ledger: write %s: %w", path, err)
	}
	if err := f.Sync(); err != nil {
		return "", fmt.Errorf("ledger: sync %s: %w", path, err)
	}

	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}
