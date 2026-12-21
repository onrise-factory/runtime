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

// CreateRun implements core.StoreTx. Per core.StoreTx's documented
// contract, a run is always created in RunQueued: run.State must be
// empty or core.RunQueued, and is stored as core.RunQueued either way.
// Any other initial state is rejected before anything is written.
func (s *storeTx) CreateRun(ctx context.Context, run core.Run) error {
	if run.State != "" && run.State != core.RunQueued {
		return fmt.Errorf("sqlite: create run %s: invalid initial state %q, want %q or empty", run.ID, run.State, core.RunQueued)
	}

	var exists int
	err := s.tx.QueryRowContext(ctx, "SELECT 1 FROM runs WHERE id = ?", run.ID).Scan(&exists)
	switch {
	case err == nil:
		return fmt.Errorf("sqlite: create run %s: %w", run.ID, core.ErrAlreadyExists)
	case !errors.Is(err, sql.ErrNoRows):
		return fmt.Errorf("sqlite: check existing run %s: %w", run.ID, err)
	}

	_, err = s.tx.ExecContext(ctx,
		"INSERT INTO runs (id, factory, state, created_at, sandbox_level, version) VALUES (?, ?, ?, ?, ?, ?)",
		run.ID, run.Factory, string(core.RunQueued), run.CreatedAt.UTC().Format(time.RFC3339Nano), run.SandboxLevel, run.Version,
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
		sandboxLevel, version     int
	)
	err := s.tx.QueryRowContext(ctx, "SELECT factory, state, created_at, sandbox_level, version FROM runs WHERE id = ?", id).
		Scan(&factory, &state, &createdAt, &sandboxLevel, &version)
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
		ID:           id,
		Factory:      factory,
		State:        core.RunState(state),
		CreatedAt:    parsed,
		SandboxLevel: sandboxLevel,
		Version:      version,
	}, nil
}

// RecordAttemptIntent implements core.StoreTx.
func (s *storeTx) RecordAttemptIntent(ctx context.Context, runID string, a core.Attempt) error {
	if err := s.requireRunExists(ctx, runID); err != nil {
		return err
	}

	var exists int
	err := s.tx.QueryRowContext(ctx, "SELECT 1 FROM attempts WHERE id = ?", string(a.ID)).Scan(&exists)
	switch {
	case err == nil:
		return nil // repeat call: no-op per core.StoreTx's documented idempotence
	case !errors.Is(err, sql.ErrNoRows):
		return fmt.Errorf("sqlite: check existing attempt %s: %w", a.ID, err)
	}

	_, err = s.tx.ExecContext(ctx,
		"INSERT INTO attempts (id, run_id, base_commit, started_at) VALUES (?, ?, ?, ?)",
		string(a.ID), runID, a.BaseCommit, a.StartedAt.UTC().Format(time.RFC3339Nano),
	)
	if err != nil {
		return fmt.Errorf("sqlite: insert attempt %s: %w", a.ID, err)
	}
	return nil
}

func (s *storeTx) SetSandboxStartedAt(ctx context.Context, attemptID string, startedAt time.Time) error {
	result, err := s.tx.ExecContext(ctx, "UPDATE attempts SET sandbox_started_at = ? WHERE id = ?", startedAt.UTC().Format(time.RFC3339Nano), attemptID)
	if err != nil {
		return fmt.Errorf("sqlite: record sandbox start for %s: %w", attemptID, err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("sqlite: record sandbox start for %s: %w", attemptID, core.ErrNotFound)
	}
	return nil
}

// UpdateRunState implements core.StoreTx. Per design.md's orchestrator
// revision, the version is checked before the transition: once a winner
// advances Version, every other concurrent caller holding the stale
// version gets *core.ConflictError, never a same-state
// *core.InvalidTransitionError.
func (s *storeTx) UpdateRunState(ctx context.Context, id string, version int, to core.RunState) error {
	var (
		currentState   string
		currentVersion int
	)
	err := s.tx.QueryRowContext(ctx, "SELECT state, version FROM runs WHERE id = ?", id).Scan(&currentState, &currentVersion)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return fmt.Errorf("sqlite: update run %s: %w", id, core.ErrNotFound)
	case err != nil:
		return fmt.Errorf("sqlite: read run %s: %w", id, err)
	}

	if currentVersion != version {
		return &core.ConflictError{RunID: id}
	}

	from := core.RunState(currentState)
	if !core.CanTransition(from, to) {
		return &core.InvalidTransitionError{From: from, To: to}
	}

	result, err := s.tx.ExecContext(ctx,
		"UPDATE runs SET state = ?, version = version + 1 WHERE id = ? AND version = ?",
		string(to), id, version,
	)
	if err != nil {
		return fmt.Errorf("sqlite: update run %s: %w", id, err)
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("sqlite: update run %s: rows affected: %w", id, err)
	}
	if rows == 0 {
		// Defensive: under the single-writer serialization WithTx relies
		// on, this should not happen once the checks above passed.
		return &core.ConflictError{RunID: id}
	}
	return nil
}

// RecordCheckAttempt implements core.StoreTx.
func (s *storeTx) RecordCheckAttempt(ctx context.Context, runID string, c core.CheckAttempt) error {
	if err := s.requireRunExists(ctx, runID); err != nil {
		return err
	}

	_, err := s.tx.ExecContext(ctx, `
		INSERT INTO check_attempts (run_id, name, attempt, passed, started_at, ended_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(name, attempt) DO UPDATE SET
			passed = excluded.passed,
			started_at = excluded.started_at,
			ended_at = excluded.ended_at
	`, runID, c.Name, string(c.Attempt), c.Passed, c.StartedAt.UTC().Format(time.RFC3339Nano), c.EndedAt.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return fmt.Errorf("sqlite: record check attempt %s/%s: %w", c.Name, c.Attempt, err)
	}
	return nil
}

// requireRunExists returns an error satisfying errors.Is(err,
// core.ErrNotFound) if runID does not name an existing run.
func (s *storeTx) requireRunExists(ctx context.Context, runID string) error {
	var exists int
	err := s.tx.QueryRowContext(ctx, "SELECT 1 FROM runs WHERE id = ?", runID).Scan(&exists)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return fmt.Errorf("sqlite: run %s: %w", runID, core.ErrNotFound)
	case err != nil:
		return fmt.Errorf("sqlite: check run %s: %w", runID, err)
	}
	return nil
}
