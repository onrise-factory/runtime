package events

import (
	"context"
	"errors"
	"github.com/onrise-factory/runtime/internal/core"
	"os"
	"path/filepath"
	"testing"
)

func TestPrepareDatabaseFilePrivateBeforeOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.sqlite")
	if err := prepareDatabaseFile(path); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("created mode = %04o, want 0600", info.Mode().Perm())
	}
}

func TestStorePendingSurvivesReopen(t *testing.T) {
	home := t.TempDir()
	a, err := Open(home)
	if err != nil {
		t.Fatal(err)
	}
	event := core.Event{Kind: IssueOpened, Repo: "acme/repo", ID: "7"}
	token, err := a.enqueue(event, "github", "7", IssueOpened, "2026-12-20T00:00:00Z", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	b, err := Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()
	got, gotToken, err := b.pending(context.Background())
	if err != nil || got != event || gotToken != token {
		t.Fatalf("pending = %+v, %q, %v", got, gotToken, err)
	}
	if err := b.ack(context.Background(), token); err != nil {
		t.Fatal(err)
	}
	if err := b.ack(context.Background(), token); err != nil {
		t.Fatal(err)
	}
	_, _, err = b.pending(context.Background())
	if !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("pending after Ack = %v", err)
	}
	if err := b.ack(context.Background(), "unknown"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("unknown Ack = %v", err)
	}
}
