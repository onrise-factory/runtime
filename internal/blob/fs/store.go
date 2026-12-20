// Package fs implements core.BlobStore on the local filesystem.
package fs

import (
	"context"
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
// real os.Rename never runs, the temp file is removed, and the final key
// is left exactly as it was before the Put call (absent, or the prior
// blob). Default: nil (no hook; every Put completes its rename).
func WithRenameHook(hook func() error) Option {
	return func(o *options) { o.renameHook = hook }
}

// Store implements core.BlobStore on the local filesystem.
type Store struct {
	blobsDir   string
	renameHook func() error
}

// New resolves the root directory (WithRoot, else ONRISE_HOME, else
// ~/.onrise), creates "<root>/blobs" at mode 0700 if missing or tightens
// an existing, wider ONRISE_HOME/root to 0700 with one warning if wider,
// and returns a Store ready to use.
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

	blobsDir := filepath.Join(root, blobsDirName)
	if err := ensureDir(blobsDir, o.logger); err != nil {
		return nil, err
	}

	return &Store{blobsDir: blobsDir, renameHook: o.renameHook}, nil
}

// resolveSafePath walks s.blobsDir/key one "/"-separated component at a
// time, using os.Lstat so a symlink planted at any level — a parent
// directory or the final path itself — is rejected before Put, Get or
// Exists ever follows it. When createDirs is true (Put only), a missing
// intermediate directory is created with os.Mkdir one level at a time
// (never os.MkdirAll, which would create and trust a whole unchecked
// chain in one call): the newly created directory is then itself
// verified by the next loop iteration. missing reports whether the
// final component does not exist; it is never true alongside a non-nil
// err.
func (s *Store) resolveSafePath(key string, createDirs bool) (path string, missing bool, err error) {
	segments := strings.Split(key, "/")
	cur := s.blobsDir
	for i, seg := range segments {
		next := filepath.Join(cur, seg)
		last := i == len(segments)-1

		info, statErr := os.Lstat(next)
		switch {
		case statErr == nil:
			if info.Mode()&os.ModeSymlink != 0 {
				return "", false, fmt.Errorf("fs: blob key %q: path component %q is a symlink: %w", key, seg, ErrInvalidKey)
			}
			if !last && !info.IsDir() {
				return "", false, fmt.Errorf("fs: blob key %q: path component %q is not a directory: %w", key, seg, ErrInvalidKey)
			}
		case os.IsNotExist(statErr):
			if last {
				return next, true, nil
			}
			if !createDirs {
				return next, true, nil
			}
			if mkErr := os.Mkdir(next, 0o700); mkErr != nil {
				return "", false, fmt.Errorf("fs: create blob directory %s: %w", next, mkErr)
			}
		default:
			return "", false, fmt.Errorf("fs: stat %s: %w", next, statErr)
		}
		cur = next
	}
	return cur, false, nil
}

// Put implements core.BlobStore.
func (s *Store) Put(ctx context.Context, key string, data io.Reader) error {
	if err := validateKey(key); err != nil {
		return err
	}

	final, _, err := s.resolveSafePath(key, true)
	if err != nil {
		return err
	}
	dir := filepath.Dir(final)

	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return fmt.Errorf("fs: create temp file in %s: %w", dir, err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("fs: chmod temp file %s: %w", tmpPath, err)
	}

	if _, err := io.Copy(tmp, data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("fs: write temp file %s: %w", tmpPath, err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("fs: fsync temp file %s: %w", tmpPath, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("fs: close temp file %s: %w", tmpPath, err)
	}

	if s.renameHook != nil {
		if err := s.renameHook(); err != nil {
			return err
		}
	}

	if err := os.Rename(tmpPath, final); err != nil {
		return fmt.Errorf("fs: rename %s to %s: %w", tmpPath, final, err)
	}
	cleanup = false
	return nil
}

// Get implements core.BlobStore.
func (s *Store) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := validateKey(key); err != nil {
		return nil, err
	}

	path, missing, err := s.resolveSafePath(key, false)
	if err != nil {
		return nil, err
	}
	if missing {
		return nil, fmt.Errorf("fs: get %s: %w", key, core.ErrNotFound)
	}

	f, err := os.Open(path) //nolint:gosec // path was just walked component-by-component by resolveSafePath, which rejects any symlink at any level
	if err != nil {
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

	_, missing, err := s.resolveSafePath(key, false)
	if err != nil {
		return false, err
	}
	return !missing, nil
}
