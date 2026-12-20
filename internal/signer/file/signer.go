// Package file implements core.Signer backed by a local Ed25519 key file.
package file

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"path/filepath"
)

// config holds New's configuration, built up by Option functions.
type config struct {
	home       string
	logger     *log.Logger
	ownerCheck OwnerCheckFunc
	closeHook  func() error
}

// Option configures New.
type Option func(*config)

// WithHome overrides ONRISE_HOME resolution; when set, resolveHome never
// reads the ONRISE_HOME env var or os.UserHomeDir. Tests use this instead
// of t.Setenv so signer tests can run without mutating process-wide state.
func WithHome(dir string) Option {
	return func(c *config) { c.home = dir }
}

// WithLogger overrides the default no-op logger. The logger receives only
// non-sensitive operational notices; never private key material.
func WithLogger(logger *log.Logger) Option {
	return func(c *config) { c.logger = logger }
}

// OwnerCheckFunc reports the owning uid of path. ok is false when
// ownership cannot be determined on the current GOOS.
type OwnerCheckFunc func(path string) (uid int, ok bool, err error)

// WithOwnerCheck overrides the default owner check (real syscall.Stat_t
// based check on linux/darwin, a no-op returning ok=false elsewhere).
// Tests use this to simulate a file owned by a different uid, since
// chown to another user is not available unprivileged in a test sandbox.
func WithOwnerCheck(check OwnerCheckFunc) Option {
	return func(c *config) { c.ownerCheck = check }
}

// WithCloseHook installs hook, called with no arguments immediately
// before New closes the file it just created on first use, after the
// key has been fully written and synced. A non-nil return from hook
// simulates a close failure: New returns that error (wrapped) and
// removes the file this call just created, through the same
// identity-guarded cleanup as a write or sync failure. The real Close
// still runs, so the file descriptor is not leaked. Tests use this to
// simulate a Close failure, which cannot otherwise be forced on a real
// file descriptor from outside the package. Default: nil (no hook;
// every claim closes normally).
func WithCloseHook(hook func() error) Option {
	return func(c *config) { c.closeHook = hook }
}

// Signer implements core.Signer (internal/core/interfaces.go) backed by
// an Ed25519 key file.
type Signer struct {
	priv  ed25519.PrivateKey
	pub   ed25519.PublicKey
	keyID string
}

// New resolves ONRISE_HOME, validates the key path's location and the
// key directory's permissions, then loads the existing key at
// ONRISE_HOME/keys/ed25519 or generates and writes a new one on first
// use. All validation and I/O happen here, not lazily in KeyID/Sign, so
// a caller learns about a refusal at construction time.
func New(opts ...Option) (*Signer, error) {
	cfg := &config{logger: log.New(io.Discard, "", 0)}
	for _, opt := range opts {
		opt(cfg)
	}

	home, err := resolveHome(cfg.home)
	if err != nil {
		return nil, err
	}

	keyDir := filepath.Join(home, "keys")
	keyPath := filepath.Join(keyDir, keyFileName)

	displayPath, err := checkNotForbidden(home, keyPath)
	if err != nil {
		return nil, err
	}

	priv, err := loadOrCreateKey(keyDir, displayPath, cfg.logger, cfg.ownerCheck, cfg.closeHook)
	if err != nil {
		return nil, err
	}

	pub, ok := priv.Public().(ed25519.PublicKey)
	if !ok {
		return nil, fmt.Errorf("signer: unexpected public key type for %s", displayPath)
	}
	sum := sha256.Sum256(pub)

	return &Signer{
		priv:  priv,
		pub:   pub,
		keyID: hex.EncodeToString(sum[:]),
	}, nil
}

// KeyID returns the signer's current key ID and the raw public key
// bytes. It does no I/O: both were validated and loaded by New.
func (s *Signer) KeyID(_ context.Context) (string, []byte, error) {
	pub := make([]byte, len(s.pub))
	copy(pub, s.pub)
	return s.keyID, pub, nil
}

// Sign returns a signature over data using the key New loaded.
func (s *Signer) Sign(_ context.Context, data []byte) ([]byte, error) {
	return ed25519.Sign(s.priv, data), nil
}
