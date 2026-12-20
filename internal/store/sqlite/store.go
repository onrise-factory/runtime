// Package sqlite implements core.Store on a modernc.org/sqlite-backed
// database file.
package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/onrise-factory/runtime/internal/core"
	_ "modernc.org/sqlite"
)

// dbFileName is the database file Open creates under the resolved root.
const dbFileName = "onrise.db"

// options holds Open's configuration, built up by Option functions.
type options struct {
	root   string
	logger *slog.Logger
}

// Option configures Open.
type Option func(*options)

// WithRoot overrides the directory Open uses instead of resolving
// ONRISE_HOME (env var) or ~/.onrise (default). Tests pass a t.TempDir().
func WithRoot(dir string) Option {
	return func(o *options) { o.root = dir }
}

// WithLogger sets the *slog.Logger Open uses to log the permission-
// tightening warning. Default: slog.Default().
func WithLogger(logger *slog.Logger) Option {
	return func(o *options) { o.logger = logger }
}

// Store implements core.Store on a modernc.org/sqlite-backed database file.
type Store struct {
	db *sql.DB
}

// dsn builds the DSN Open uses: WAL journal mode, a 5000ms busy_timeout,
// foreign_keys on, and _txlock=immediate so a plain db.Begin() already
// issues BEGIN IMMEDIATE.
func dsn(dbPath string) string {
	return fmt.Sprintf("file:%s?_journal_mode=WAL&_busy_timeout=5000&_foreign_keys=on&_txlock=immediate", dbPath)
}

// Open resolves the root directory (WithRoot, else ONRISE_HOME, else
// ~/.onrise), creates it at mode 0700 if missing or tightens it to 0700
// with one warning if wider, and opens (creating if necessary) the
// database file at "<root>/onrise.db" mode 0600 with WAL journal mode, a
// 5000ms busy_timeout, and foreign_keys=ON on every connection.
func Open(ctx context.Context, opts ...Option) (*Store, error) {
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

	dbPath := filepath.Join(root, dbFileName)
	db, err := sql.Open("sqlite", dsn(dbPath))
	if err != nil {
		return nil, fmt.Errorf("sqlite: open %s: %w", dbPath, err)
	}
	db.SetMaxOpenConns(1)

	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("sqlite: ping %s: %w", dbPath, err)
	}

	if err := os.Chmod(dbPath, 0o600); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("sqlite: chmod %s: %w", dbPath, err)
	}

	if err := migrate(ctx, db); err != nil {
		_ = db.Close()
		return nil, err
	}

	return &Store{db: db}, nil
}

// Close closes the underlying *sql.DB. Safe to call once; a second call
// returns the same error sql.DB.Close would on an already-closed DB.
func (s *Store) Close() error {
	return s.db.Close()
}

// WithTx implements core.Store. If fn panics, the transaction is rolled
// back before the panic propagates, so the connection WithTx holds (this
// Store has at most one, per SetMaxOpenConns(1)) is always released.
func (s *Store) WithTx(ctx context.Context, fn func(tx core.StoreTx) error) (err error) {
	sqlTx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("sqlite: begin transaction: %w", err)
	}

	committed := false
	defer func() {
		if !committed {
			_ = sqlTx.Rollback()
		}
	}()

	if err := fn(&storeTx{tx: sqlTx}); err != nil {
		return err
	}
	if err := sqlTx.Commit(); err != nil {
		return fmt.Errorf("sqlite: commit transaction: %w", err)
	}
	committed = true
	return nil
}
