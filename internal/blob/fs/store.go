// Package fs implements core.BlobStore on the local filesystem.
package fs

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/onrise-factory/runtime/internal/core"
)

// blobsDirName is the subdirectory of root New stores blobs under.
const blobsDirName = "blobs"

// options holds New's configuration, built up by Option functions.
type options struct {
	root       string
	logger     *slog.Logger
	renameHook func() error
}

// Option configures New.
type Option func(*options)

// WithRoot overrides the directory New uses instead of resolving
// ONRISE_HOME (env var) or ~/.onrise (default); blobs are stored under
// "<root>/blobs/". Tests pass a t.TempDir().
func WithRoot(dir string) Option {
	return func(o *options) { o.root = dir }
}

// WithLogger sets the *slog.Logger New uses to log the permission-
// tightening warning. Default: slog.Default().
func WithLogger(logger *slog.Logger) Option {
	return func(o *options) { o.logger = logger }
}

// WithRenameHook installs hook, called with no arguments immediately
// before Put renames its temp file into place, after the temp file has
// been fully written and fsynced. A non-nil return from hook simulates a
// crash between the write and the rename: Put returns that error, the
// real rename never runs, the temp file is removed, and the final key
// is left exactly as it was before the Put call (absent, or the prior
// blob). Default: nil (no hook; every Put completes its rename).
func WithRenameHook(hook func() error) Option {
	return func(o *options) { o.renameHook = hook }
}

// Store implements core.BlobStore on the local filesystem.
//
// Every key-based filesystem access goes through root, an *os.Root
// opened on "<root>/blobs" (see New): methods on an *os.Root
// resolve a name's every path component beneath that directory in one
// kernel-level operation and refuse to follow a symlink that would
// leave it, so a key cannot escape the blob root — whether the symlink
// sits at an intermediate component or at the final one — and there is
// no separate check-then-use window between validating a path and
// using it.
type Store struct {
	root       *os.Root
	renameHook func() error
}

// New resolves the root directory (WithRoot, else ONRISE_HOME, else
// ~/.onrise), creates "<root>/blobs" at mode 0700 if missing or tightens
// an existing, wider ONRISE_HOME/root or blobs directory to 0700 with
// one warning if wider, confines all further filesystem access to
// "<root>/blobs" via os.Root, and returns a Store ready to use.
//
// Opening that confinement is itself two os.Root calls, not one: New
// first opens root (following a symlink there, same as plain os.Open
// would — root itself is not confined to anywhere, unlike blobs), then
// resolves "blobs" through that *os.Root rather than by path. Looked up
// this way, "blobs" cannot be swapped for a symlink pointing outside
// root between a separate check and this call, because there is no
// separate call: the lookup and the escape check are the same
// kernel-level operation os.Root always performs, the same as for an
// ordinary key.
func New(opts ...Option) (*Store, error) {
	o := &options{logger: slog.Default()}
	for _, opt := range opts {
		opt(o)
	}

	root, err := resolveRoot(o.root)
	if err != nil {
		return nil, err
	}
	if err := ensureDir(root, o.logger); err != nil {
		return nil, err
	}

	homeRoot, err := os.OpenRoot(root)
	if err != nil {
		return nil, fmt.Errorf("fs: open root directory %s: %w", root, err)
	}
	defer func() { _ = homeRoot.Close() }()

	if err := ensureBlobsDir(homeRoot, o.logger); err != nil {
		return nil, err
	}

	blobsRoot, err := homeRoot.OpenRoot(blobsDirName)
	if err != nil {
		return nil, fmt.Errorf("fs: open %s under %s: %w", blobsDirName, root, err)
	}

	return &Store{root: blobsRoot, renameHook: o.renameHook}, nil
}

// Close releases the directory handle New opened on the blobs
// directory. Safe to call once; a Store that is never explicitly closed
// still releases it eventually (os.Root arranges a finalizer), so Close
// is for deterministic cleanup rather than correctness.
func (s *Store) Close() error {
	return s.root.Close()
}

// keyEscapeError reports, as a wrapped ErrInvalidKey, whether err is the
// error an *os.Root method returns when some component of a name —
// resolved through a symlink — would leave the root. Go 1.27's os.Root
// has no exported sentinel for this case (the underlying error is the
// unexported os.errPathEscapes, surfaced only as the fixed error text
// "path escapes from parent"), so detecting it is necessarily by
// substring match rather than errors.Is; this is also why every
// *os.Root call site below checks it first, before any other error
// classification. Returns nil if err is nil or is not that error.
func keyEscapeError(key string, err error) error {
	if err == nil || !strings.Contains(err.Error(), "path escapes from parent") {
		return nil
	}
	return fmt.Errorf("fs: blob key %q escapes the blob root: %w", key, ErrInvalidKey)
}

// createTemp creates a new, empty file with a random name under dir
// (relative to s.root; "" for the blobs root itself) and returns it
// along with its name relative to s.root.
func (s *Store) createTemp(dir string) (*os.File, string, error) {
	const attempts = 10
	for i := 0; i < attempts; i++ {
		suffix, err := randomSuffix()
		if err != nil {
			return nil, "", fmt.Errorf("fs: generate temp file name: %w", err)
		}
		name := ".tmp-" + suffix
		if dir != "" {
			name = filepath.Join(dir, name)
		}
		f, err := s.root.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			return f, name, nil
		}
		if !os.IsExist(err) {
			return nil, "", err
		}
	}
	return nil, "", fmt.Errorf("fs: could not create a unique temp file under %q after %d attempts", dir, attempts)
}

// randomSuffix returns 24 hex characters (96 random bits) for a temp
// file name.
func randomSuffix() (string, error) {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// relKeyDir splits key (already validated, "/"-separated) into an
// OS-native relative path for s.root, and that path's directory
// ("" for the blobs root itself, never ".").
func relKeyDir(key string) (relKey, dir string) {
	relKey = filepath.FromSlash(key)
	dir = filepath.Dir(relKey)
	if dir == "." {
		dir = ""
	}
	return relKey, dir
}

// Put implements core.BlobStore.
func (s *Store) Put(ctx context.Context, key string, data io.Reader) error {
	if err := validateKey(key); err != nil {
		return err
	}
	relKey, dir := relKeyDir(key)

	if dir != "" {
		if err := s.root.MkdirAll(dir, 0o700); err != nil {
			if wrapped := keyEscapeError(key, err); wrapped != nil {
				return wrapped
			}
			return fmt.Errorf("fs: create blob directory %s: %w", dir, err)
		}
	}

	tmp, tmpName, err := s.createTemp(dir)
	if err != nil {
		return fmt.Errorf("fs: create temp file under %s: %w", dir, err)
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = s.root.Remove(tmpName)
		}
	}()

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("fs: chmod temp file %s: %w", tmpName, err)
	}

	if _, err := io.Copy(tmp, data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("fs: write temp file %s: %w", tmpName, err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("fs: fsync temp file %s: %w", tmpName, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("fs: close temp file %s: %w", tmpName, err)
	}

	if s.renameHook != nil {
		if err := s.renameHook(); err != nil {
			return err
		}
	}

	// os.Rename, and so *os.Root's Rename, never follows a symlink at
	// its destination's final path component: it replaces that
	// directory entry itself, so renaming over a pre-existing symlink
	// here can never write through it, escaping or not. This Lstat is
	// therefore not a security check — only to keep Put's policy
	// consistent with Get and Exists, which do refuse a key already
	// backed by a symlink, rather than silently replacing it.
	if info, err := s.root.Lstat(relKey); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("fs: blob key %q: a symlink already exists at this key: %w", key, ErrInvalidKey)
		}
	} else if wrapped := keyEscapeError(key, err); wrapped != nil {
		return wrapped
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("fs: lstat %s: %w", relKey, err)
	}

	if err := s.root.Rename(tmpName, relKey); err != nil {
		if wrapped := keyEscapeError(key, err); wrapped != nil {
			return wrapped
		}
		return fmt.Errorf("fs: rename %s to %s: %w", tmpName, relKey, err)
	}
	cleanup = false
	return nil
}

// Get implements core.BlobStore.
func (s *Store) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := validateKey(key); err != nil {
		return nil, err
	}
	relKey, _ := relKeyDir(key)

	f, err := s.root.Open(relKey)
	if err != nil {
		if wrapped := keyEscapeError(key, err); wrapped != nil {
			return nil, wrapped
		}
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("fs: get %s: %w", key, core.ErrNotFound)
		}
		return nil, fmt.Errorf("fs: open %s: %w", key, err)
	}
	return f, nil
}

// Exists implements core.BlobStore.
func (s *Store) Exists(ctx context.Context, key string) (bool, error) {
	if err := validateKey(key); err != nil {
		return false, err
	}
	relKey, _ := relKeyDir(key)

	if _, err := s.root.Stat(relKey); err != nil {
		if wrapped := keyEscapeError(key, err); wrapped != nil {
			return false, wrapped
		}
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, fmt.Errorf("fs: stat %s: %w", key, err)
	}
	return true, nil
}
