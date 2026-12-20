package sqlite

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strconv"
	"time"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// ErrNewerSchema is wrapped (fmt.Errorf's %w) into the error Open returns
// when the database's schema_migrations table records a version higher
// than this binary's embedded migrations know. errors.Is(err,
// ErrNewerSchema) reports true in that case.
var ErrNewerSchema = errors.New("database was created by a newer onrise")

const bootstrapSchemaMigrations = `
CREATE TABLE IF NOT EXISTS schema_migrations (
    version    INTEGER PRIMARY KEY,
    applied_at TEXT NOT NULL
)`

// migration is one embedded, numbered migration file.
type migration struct {
	version int
	name    string
	sql     string
}

// loadMigrations reads every embedded migrations/*.sql file, parses its
// leading digits as its version number, and returns them sorted
// numerically.
func loadMigrations() ([]migration, error) {
	entries, err := migrationFiles.ReadDir("migrations")
	if err != nil {
		return nil, fmt.Errorf("sqlite: read embedded migrations: %w", err)
	}

	migrations := make([]migration, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		version, err := parseMigrationVersion(entry.Name())
		if err != nil {
			return nil, err
		}
		data, err := fs.ReadFile(migrationFiles, "migrations/"+entry.Name())
		if err != nil {
			return nil, fmt.Errorf("sqlite: read embedded migration %s: %w", entry.Name(), err)
		}
		migrations = append(migrations, migration{version: version, name: entry.Name(), sql: string(data)})
	}

	sort.Slice(migrations, func(i, j int) bool { return migrations[i].version < migrations[j].version })
	return migrations, nil
}

// parseMigrationVersion parses the leading digits of name (e.g.
// "0001_init.sql" -> 1) as a migration version number.
func parseMigrationVersion(name string) (int, error) {
	i := 0
	for i < len(name) && name[i] >= '0' && name[i] <= '9' {
		i++
	}
	if i == 0 {
		return 0, fmt.Errorf("sqlite: migration file %q has no leading version number", name)
	}
	version, err := strconv.Atoi(name[:i])
	if err != nil {
		return 0, fmt.Errorf("sqlite: migration file %q: parse version: %w", name, err)
	}
	return version, nil
}

// migrate bootstraps schema_migrations, rejects with ErrNewerSchema if the
// database already records a version higher than the embedded set knows,
// and applies every embedded migration not yet recorded, each inside its
// own transaction, in numeric order.
func migrate(ctx context.Context, db *sql.DB) error {
	migrations, err := loadMigrations()
	if err != nil {
		return err
	}
	maxEmbedded := 0
	for _, m := range migrations {
		if m.version > maxEmbedded {
			maxEmbedded = m.version
		}
	}

	if _, err := db.ExecContext(ctx, bootstrapSchemaMigrations); err != nil {
		return fmt.Errorf("sqlite: bootstrap schema_migrations: %w", err)
	}

	var current int
	if err := db.QueryRowContext(ctx, "SELECT COALESCE(MAX(version), 0) FROM schema_migrations").Scan(&current); err != nil {
		return fmt.Errorf("sqlite: read schema_migrations version: %w", err)
	}
	if current > maxEmbedded {
		return fmt.Errorf("%w: database schema_migrations records version %d, this binary only knows up to %d", ErrNewerSchema, current, maxEmbedded)
	}

	for _, m := range migrations {
		if m.version <= current {
			continue
		}
		if err := applyMigration(ctx, db, m); err != nil {
			return err
		}
	}
	return nil
}

func applyMigration(ctx context.Context, db *sql.DB, m migration) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("sqlite: begin migration %s: %w", m.name, err)
	}
	if _, err := tx.ExecContext(ctx, m.sql); err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("sqlite: apply migration %s: %w", m.name, err)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)", m.version, time.Now().UTC().Format(time.RFC3339)); err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("sqlite: record migration %s: %w", m.name, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("sqlite: commit migration %s: %w", m.name, err)
	}
	return nil
}
