package events

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	_ "modernc.org/sqlite"
)

// Store holds delivery and polling state independently of the core store.
type Store struct {
	db *sql.DB
	mu sync.Mutex
}

// Open opens events.sqlite under home, ONRISE_HOME, or ~/.onrise.
func Open(home string) (*Store, error) {
	if home == "" {
		home = os.Getenv("ONRISE_HOME")
	}
	if home == "" {
		dir, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		home = filepath.Join(dir, ".onrise")
	}
	if err := os.MkdirAll(home, 0700); err != nil { //nolint:gosec // caller-selected ONRISE_HOME
		return nil, err
	}
	path := filepath.Join(home, "events.sqlite")
	if err := prepareDatabaseFile(path); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	schema := []string{
		`CREATE TABLE IF NOT EXISTS seen(source TEXT, object_id TEXT, event_type TEXT, updated_at TEXT, PRIMARY KEY(source,object_id,event_type,updated_at))`,
		`CREATE TABLE IF NOT EXISTS deliveries(token TEXT PRIMARY KEY, source TEXT, object_id TEXT, event_type TEXT, updated_at TEXT, repo TEXT, state TEXT, event_id TEXT)`,
		`CREATE TABLE IF NOT EXISTS cursors(resource TEXT PRIMARY KEY, since_at TEXT, etag TEXT)`,
		`CREATE TABLE IF NOT EXISTS issued_issues(repo TEXT, issue_number INTEGER, PRIMARY KEY(repo,issue_number))`,
		`CREATE TABLE IF NOT EXISTS issue_labels(repo TEXT, issue_number INTEGER, label TEXT, PRIMARY KEY(repo,issue_number,label))`,
		`CREATE TABLE IF NOT EXISTS observed_issues(repo TEXT, issue_number INTEGER, PRIMARY KEY(repo,issue_number))`,
		`CREATE TABLE IF NOT EXISTS tracked_prs(repo TEXT, pr_number INTEGER, run_id TEXT, PRIMARY KEY(repo,pr_number))`,
		`PRAGMA user_version=1`,
	}
	for _, q := range schema {
		if _, err := db.Exec(q); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("events: migrate: %w", err)
		}
	}
	return &Store{db: db}, nil
}

func prepareDatabaseFile(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0600) //nolint:gosec // resolved ONRISE_HOME database path
	if err != nil {
		return err
	}
	if err := f.Chmod(0600); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func (s *Store) Close() error { return s.db.Close() }

// Track registers a PR as belonging to a run before returning.
func (s *Store) Track(pr PR, runID string) error {
	if pr.Owner == "" || pr.Repo == "" || pr.Number <= 0 || runID == "" {
		return fmt.Errorf("events: invalid PR registration")
	}
	_, err := s.db.Exec(`INSERT INTO tracked_prs(repo,pr_number,run_id) VALUES(?,?,?) ON CONFLICT(repo,pr_number) DO UPDATE SET run_id=excluded.run_id`, pr.Owner+"/"+pr.Repo, pr.Number, runID)
	return err
}

// Tracked returns the PRs registered for one repository.
func (s *Store) Tracked(owner, repo string) ([]PR, error) {
	rows, err := s.db.Query(`SELECT pr_number FROM tracked_prs WHERE repo=? ORDER BY pr_number`, owner+"/"+repo)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []PR
	for rows.Next() {
		var n int
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, PR{Owner: owner, Repo: repo, Number: n})
	}
	return out, rows.Err()
}

// Cursor returns the durable since and ETag for one resource.
func (s *Store) Cursor(resource string) (time.Time, string, error) {
	var raw, etag string
	err := s.db.QueryRow(`SELECT since_at,etag FROM cursors WHERE resource=?`, resource).Scan(&raw, &etag)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, "", nil
	}
	if err != nil {
		return time.Time{}, "", err
	}
	at, err := time.Parse(time.RFC3339Nano, raw)
	return at, etag, err
}

// SaveCursor advances a resource only after its candidates are durable.
func (s *Store) SaveCursor(resource string, since time.Time, etag string) error {
	_, err := s.db.Exec(`INSERT INTO cursors(resource,since_at,etag) VALUES(?,?,?) ON CONFLICT(resource) DO UPDATE SET since_at=excluded.since_at,etag=excluded.etag`, resource, since.UTC().Format(time.RFC3339Nano), etag)
	return err
}

func tokenFor(source, id, kind, updated string) core.DeliveryToken {
	sum := sha256.Sum256([]byte(strings.Join([]string{source, id, kind, updated}, "\x00")))
	return core.DeliveryToken(hex.EncodeToString(sum[:]))
}

// Enqueue persists a delivery once. A run-starting issue reserves its number
// atomically, preventing later labels from starting a second run.
func (s *Store) Enqueue(event core.Event, source, id, kind, updated string, runStart bool) (core.DeliveryToken, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback() }()
	token := tokenFor(source, id, kind, updated)
	var exists int
	err = tx.QueryRow(`SELECT 1 FROM seen WHERE source=? AND object_id=? AND event_type=? AND updated_at=?`, source, id, kind, updated).Scan(&exists)
	if err == nil {
		return "", nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if runStart {
		var n int
		if _, err := fmt.Sscanf(event.ID, "%d", &n); err != nil {
			return "", err
		}
		res, err := tx.Exec(`INSERT OR IGNORE INTO issued_issues(repo,issue_number) VALUES(?,?)`, event.Repo, n)
		if err != nil {
			return "", err
		}
		count, err := res.RowsAffected()
		if err != nil {
			return "", err
		}
		if count == 0 {
			return "", nil
		}
	}
	_, err = tx.Exec(`INSERT OR IGNORE INTO deliveries(token,source,object_id,event_type,updated_at,repo,state,event_id) VALUES(?,?,?,?,?,?,?,?)`, token, source, id, kind, updated, event.Repo, "pending", event.ID)
	if err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return token, nil
}

func (s *Store) enqueue(e core.Event, source, id, kind, updated string, runStart bool) (core.DeliveryToken, error) {
	return s.Enqueue(e, source, id, kind, updated, runStart)
}

// Pending returns the oldest unacknowledged delivery.
func (s *Store) Pending(ctx context.Context) (core.Event, core.DeliveryToken, error) {
	var token, kind, repo, id string
	err := s.db.QueryRowContext(ctx, `SELECT token,event_type,repo,event_id FROM deliveries WHERE state='pending' ORDER BY rowid LIMIT 1`).Scan(&token, &kind, &repo, &id)
	if errors.Is(err, sql.ErrNoRows) {
		return core.Event{}, "", core.ErrNotFound
	}
	if err != nil {
		return core.Event{}, "", err
	}
	return core.Event{Kind: kind, Repo: repo, ID: id}, core.DeliveryToken(token), nil
}
func (s *Store) pending(ctx context.Context) (core.Event, core.DeliveryToken, error) {
	return s.Pending(ctx)
}

// Ack marks a delivery seen; duplicate acknowledgements succeed.
func (s *Store) Ack(ctx context.Context, token core.DeliveryToken) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var source, id, kind, updated, state string
	err = tx.QueryRowContext(ctx, `SELECT source,object_id,event_type,updated_at,state FROM deliveries WHERE token=?`, token).Scan(&source, &id, &kind, &updated, &state)
	if errors.Is(err, sql.ErrNoRows) {
		return core.ErrNotFound
	}
	if err != nil {
		return err
	}
	if state == "acked" {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO seen VALUES(?,?,?,?)`, source, id, kind, updated); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE deliveries SET state='acked' WHERE token=?`, token); err != nil {
		return err
	}
	return tx.Commit()
}
func (s *Store) ack(ctx context.Context, token core.DeliveryToken) error { return s.Ack(ctx, token) }

// ProcessIssue records a sighting and any matching delivery in one transaction.
// decide returns an event kind, or empty when the observation matches no trigger.
func (s *Store) ProcessIssue(repo string, number int, labels []string, updated string, decide func(first bool, freshLabels []string) string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.Exec(`INSERT OR IGNORE INTO observed_issues(repo,issue_number) VALUES(?,?)`, repo, number)
	if err != nil {
		return err
	}
	count, err := res.RowsAffected()
	if err != nil {
		return err
	}
	var fresh []string
	for _, label := range labels {
		res, err := tx.Exec(`INSERT OR IGNORE INTO issue_labels(repo,issue_number,label) VALUES(?,?,?)`, repo, number, label)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n > 0 {
			fresh = append(fresh, label)
		}
	}
	kind := decide(count > 0, fresh)
	if kind != "" {
		res, err := tx.Exec(`INSERT OR IGNORE INTO issued_issues(repo,issue_number) VALUES(?,?)`, repo, number)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n > 0 {
			id := fmt.Sprintf("%s#%d", repo, number)
			token := tokenFor(SourceGitHub, id, kind, updated)
			_, err = tx.Exec(`INSERT OR IGNORE INTO deliveries(token,source,object_id,event_type,updated_at,repo,state,event_id) VALUES(?,?,?,?,?,?,?,?)`, token, SourceGitHub, id, kind, updated, repo, "pending", fmt.Sprint(number))
			if err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}
