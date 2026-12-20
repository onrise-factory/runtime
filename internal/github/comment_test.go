package github

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// buildCommentFixture returns total comments, each authored by a filler
// user, except index markerIndex which carries marker in its body and is
// authored by the user with markerAuthorID.
func buildCommentFixture(total, markerIndex int, marker string, markerAuthorID int64) []commentWire {
	comments := make([]commentWire, total)
	for i := range comments {
		comments[i] = commentWire{
			ID:   int64(i + 1),
			Body: fmt.Sprintf("comment %d", i+1),
			User: ghUser{ID: 111, Login: "someone-else"},
		}
	}
	comments[markerIndex] = commentWire{
		ID:   int64(markerIndex + 1),
		Body: marker + "\nsome body",
		User: ghUser{ID: markerAuthorID, Login: "onrise-bot"},
	}
	return comments
}

// newCommentFixtureServer mounts fakeUserHandler for me and store's
// handlers under the standard issue-comments routes on a fresh fakeServer.
func newCommentFixtureServer(t *testing.T, me ghUser, store *commentFixtureStore) *fakeServer {
	t.Helper()
	srv := newFakeServer(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /user", fakeUserHandler(me))
	mux.HandleFunc("GET /repos/{owner}/{repo}/issues/{number}/comments", store.handleList)
	mux.HandleFunc("POST /repos/{owner}/{repo}/issues/{number}/comments", store.handleCreate)
	srv.SetHandler(mux.ServeHTTP)
	return srv
}

func TestFindCommentByMarker_FollowsPagination(t *testing.T) {
	const total = 110
	const markerIndex = 75 // page 2 of 50-per-page (indices 50-99)
	marker := Marker("run-1", "step-1", "1")

	store := &commentFixtureStore{comments: buildCommentFixture(total, markerIndex, marker, 7)}
	srv := newCommentFixtureServer(t, ghUser{ID: 7, Login: "onrise-bot"}, store)
	c := newTestClient(t, srv)

	comment, found, err := c.FindCommentByMarker(context.Background(), "o", "r", 1, marker)
	if err != nil {
		t.Fatalf("FindCommentByMarker() unexpected error: %v", err)
	}
	if !found {
		t.Fatal("FindCommentByMarker() found = false, want true")
	}
	if comment.ID != int64(markerIndex+1) {
		t.Fatalf("comment.ID = %d, want %d", comment.ID, markerIndex+1)
	}
	if !strings.Contains(comment.Body, marker) {
		t.Fatalf("comment.Body = %q, want to contain marker %q", comment.Body, marker)
	}
	if got := srv.RequestCount(); got != 3 {
		t.Fatalf("fake server received %d requests, want 3 (user + 2 comment pages)", got)
	}
}

func TestFindCommentByMarker_IgnoresOtherAuthor(t *testing.T) {
	const total = 110
	const markerIndex = 75
	marker := Marker("run-1", "step-1", "1")

	store := &commentFixtureStore{comments: buildCommentFixture(total, markerIndex, marker, 999)}
	srv := newCommentFixtureServer(t, ghUser{ID: 7, Login: "onrise-bot"}, store)
	c := newTestClient(t, srv)

	comment, found, err := c.FindCommentByMarker(context.Background(), "o", "r", 1, marker)
	if err != nil {
		t.Fatalf("FindCommentByMarker() unexpected error: %v", err)
	}
	if found {
		t.Fatalf("FindCommentByMarker() found = true (comment %+v), want false: marker authored by a different user", comment)
	}
}

func TestPostComment_SkipsIfMarkerFound(t *testing.T) {
	const total = 110
	const markerIndex = 75
	run, step, attempt := "run-1", "step-1", "1"
	marker := Marker(run, step, attempt)

	store := &commentFixtureStore{comments: buildCommentFixture(total, markerIndex, marker, 7)}
	srv := newCommentFixtureServer(t, ghUser{ID: 7, Login: "onrise-bot"}, store)
	c := newTestClient(t, srv)

	comment, created, err := c.PostComment(context.Background(), "o", "r", 1, run, step, attempt, "hello")
	if err != nil {
		t.Fatalf("PostComment() unexpected error: %v", err)
	}
	if created {
		t.Fatal("PostComment() created = true, want false: marker already present")
	}
	if comment.ID != int64(markerIndex+1) {
		t.Fatalf("comment.ID = %d, want %d", comment.ID, markerIndex+1)
	}
	if got := store.PostCount(); got != 0 {
		t.Fatalf("store.PostCount() = %d, want 0", got)
	}
}

func TestPostComment_CreatesWhenAbsent(t *testing.T) {
	run, step, attempt := "run-1", "step-1", "1"
	marker := Marker(run, step, attempt)

	store := &commentFixtureStore{}
	srv := newCommentFixtureServer(t, ghUser{ID: 7, Login: "onrise-bot"}, store)
	c := newTestClient(t, srv)

	comment, created, err := c.PostComment(context.Background(), "o", "r", 1, run, step, attempt, "hello")
	if err != nil {
		t.Fatalf("PostComment() unexpected error: %v", err)
	}
	if !created {
		t.Fatal("PostComment() created = false, want true: no existing marker")
	}
	if !strings.HasPrefix(comment.Body, marker) {
		t.Fatalf("comment.Body = %q, want prefix %q", comment.Body, marker)
	}
	if got := store.PostCount(); got != 1 {
		t.Fatalf("store.PostCount() = %d, want 1", got)
	}
}
