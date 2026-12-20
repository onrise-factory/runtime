package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
)

// storeTx implements core.StoreTx over one *sql.Tx.
type storeTx struct {
	tx *sql.Tx
}

// CreateRun implements core.StoreTx.
func (s *storeTx) CreateRun(ctx context.Context, run core.Run) error {
	var exists int
	err := s.tx.QueryRowContext(ctx, "SELECT 1 FROM runs WHERE id = ?", run.ID).Scan(&exists)
	switch {
	case err == nil:
		return fmt.Errorf("sqlite: create run %s: %w", run.ID, core.ErrAlreadyExists)
	case !errors.Is(err, sql.ErrNoRows):
		return fmt.Errorf("sqlite: check existing run %s: %w", run.ID, err)
	}

	_, err = s.tx.ExecContext(ctx,
		"INSERT INTO runs (id, factory, state, created_at, version) VALUES (?, ?, ?, ?, ?)",
		run.ID, run.Factory, string(run.State), run.CreatedAt.UTC().Format(time.RFC3339Nano), run.Version,
	)
	if err != nil {
		return fmt.Errorf("sqlite: insert run %s: %w", run.ID, err)
	}
	return nil
}

// GetRun implements core.StoreTx.
func (s *storeTx) GetRun(ctx context.Context, id string) (core.Run, error) {
	var (
		factory, state, createdAt string
		version                   int
	)
	err := s.tx.QueryRowContext(ctx, "SELECT factory, state, created_at, version FROM runs WHERE id = ?", id).
		Scan(&factory, &state, &createdAt, &version)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return core.Run{}, fmt.Errorf("sqlite: get run %s: %w", id, core.ErrNotFound)
	case err != nil:
		return core.Run{}, fmt.Errorf("sqlite: get run %s: %w", id, err)
	}

	parsed, err := time.Parse(time.RFC3339Nano, createdAt)
	if err != nil {
		return core.Run{}, fmt.Errorf("sqlite: parse created_at for run %s: %w", id, err)
	}

	return core.Run{
		ID:        id,
		Factory:   factory,
		State:     core.RunState(state),
		CreatedAt: parsed,
		Version:   version,
	}, nil
}

// RecordAttemptIntent implements core.StoreTx. Implemented in Slice 4.
func (s *storeTx) RecordAttemptIntent(ctx context.Context, runID string, a core.Attempt) error {
	return errNotImplemented
}

// UpdateRunState implements core.StoreTx. Implemented in Slice 4.
func (s *storeTx) UpdateRunState(ctx context.Context, id string, version int, to core.RunState) error {
	return errNotImplemented
}

// RecordCheckAttempt implements core.StoreTx. Implemented in Slice 4.
func (s *storeTx) RecordCheckAttempt(ctx context.Context, runID string, c core.CheckAttempt) error {
	return errNotImplemented
}

var errNotImplemented = fmt.Errorf("sqlite: not implemented")
