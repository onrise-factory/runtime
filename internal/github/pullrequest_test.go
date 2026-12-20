package github

import (
	"context"
	"net/http"
	"testing"
)

func newPullFixtureServer(t *testing.T, store *pullFixtureStore) *fakeServer {
	t.Helper()
	srv := newFakeServer(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls", store.handleList)
	mux.HandleFunc("POST /repos/{owner}/{repo}/pulls", store.handleCreate)
	srv.SetHandler(mux.ServeHTTP)
	return srv
}

func seedOpenPR(number int, head string) prWire {
	pr := prWire{Number: number, State: "open", Draft: true, HTMLURL: "https://example.invalid/pull/1"}
	pr.Head.Ref = head
	return pr
}

func TestOpenDraftPR_Idempotent(t *testing.T) {
	store := &pullFixtureStore{prs: []prWire{seedOpenPR(1, "onrise/run-1")}}
	srv := newPullFixtureServer(t, store)
	c := newTestClient(t, srv)

	first, err := c.OpenDraftPR(context.Background(), "o", "r", "onrise/run-1", "main", "title", "body")
	if err != nil {
		t.Fatalf("OpenDraftPR() unexpected error: %v", err)
	}
	second, err := c.OpenDraftPR(context.Background(), "o", "r", "onrise/run-1", "main", "title", "body")
	if err != nil {
		t.Fatalf("OpenDraftPR() unexpected error: %v", err)
	}

	if first.Number != 1 || second.Number != 1 {
		t.Fatalf("OpenDraftPR() returned Number %d then %d, want both 1", first.Number, second.Number)
	}
	if got := store.PostCount(); got != 0 {
		t.Fatalf("store.PostCount() = %d, want 0 (the seeded PR was never created by a POST)", got)
	}
}

func TestOpenDraftPR_CreatesWhenAbsent(t *testing.T) {
	store := &pullFixtureStore{}
	srv := newPullFixtureServer(t, store)
	c := newTestClient(t, srv)

	pr, err := c.OpenDraftPR(context.Background(), "o", "r", "onrise/run-2", "main", "title", "body")
	if err != nil {
		t.Fatalf("OpenDraftPR() unexpected error: %v", err)
	}
	if !pr.Draft {
		t.Fatal("OpenDraftPR() Draft = false, want true")
	}
	if got := store.PostCount(); got != 1 {
		t.Fatalf("store.PostCount() = %d, want 1", got)
	}
}
