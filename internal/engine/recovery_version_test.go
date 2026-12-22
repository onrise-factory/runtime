package engine_test

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/engine"
)

func TestRecover_MixedVersionsOnOneExecutorRemainPending(t *testing.T) {
	ctx := context.Background()
	root, store := openRootedStore(t)
	first, err := engine.Open(ctx, root, store, &countedExecutor{})
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 2)
	for i := range ids {
		run := createRun(t, store, fmt.Sprintf("mixed-version-%d", i))
		attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
		ids[i] = string(attempt.ID)
		if err := first.Start(ctx, run.ID, attempt, "approval"); err != nil {
			t.Fatal(err)
		}
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(root, "onrise.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.ExecContext(ctx, "UPDATE workflow_status SET application_version = 'incompatible-version' WHERE workflow_uuid = ?", ids[1]); err != nil {
		t.Fatal(err)
	}
	second, err := engine.Open(ctx, root, store, &countedExecutor{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = second.Close() }()
	if err := second.Recover(ctx); err == nil || !strings.Contains(err.Error(), "incompatible") {
		t.Fatalf("Recover = %v, want explicit incompatible-version error", err)
	}
	for _, id := range ids {
		var status string
		var queue sql.NullString
		if err := db.QueryRowContext(ctx, "SELECT status, queue_name FROM workflow_status WHERE workflow_uuid = ?", id).Scan(&status, &queue); err != nil {
			t.Fatal(err)
		}
		if status != "PENDING" || queue.Valid {
			t.Fatalf("workflow %s = %s/%q, want untouched PENDING", id, status, queue.String)
		}
	}
}

func TestRecover_LegacyLocalVersionWaitsForLiveOwner(t *testing.T) {
	ctx := context.Background()
	root, store := openRootedStore(t)
	first, err := engine.Open(ctx, root, store, &countedExecutor{})
	if err != nil {
		t.Fatal(err)
	}
	run := createRun(t, store, "legacy-live")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	if err := first.Start(ctx, run.ID, attempt, "approval"); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(root, "onrise.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	second, err := engine.Open(ctx, root, store, &countedExecutor{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = second.Close(); _ = first.Close() }()
	if err := second.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	var queue sql.NullString
	if err := db.QueryRowContext(ctx, "SELECT queue_name FROM workflow_status WHERE workflow_uuid = ?", string(attempt.ID)).Scan(&queue); err != nil {
		t.Fatal(err)
	}
	if queue.Valid {
		t.Fatalf("live owner's workflow requeued: %q", queue.String)
	}
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "UPDATE workflow_status SET application_name = NULL WHERE workflow_uuid = ?", string(attempt.ID)); err != nil {
		t.Fatal(err)
	}
	third, err := engine.Open(ctx, root, store, &countedExecutor{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = third.Close() }()
	if err := third.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, "SELECT queue_name FROM workflow_status WHERE workflow_uuid = ?", string(attempt.ID)).Scan(&queue); err != nil {
		t.Fatal(err)
	}
	if !queue.Valid || queue.String == "" {
		t.Fatal("compatible legacy local workflow was not requeued")
	}
}
