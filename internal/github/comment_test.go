package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// mustMarker calls Marker and fails the test if it errors — used by tests
// whose run/step/attempt values are always safe literals, so the only
// thing worth asserting is the usual happy path.
func mustMarker(t *testing.T, run, step, attempt string) string {
	t.Helper()
	marker, err := Marker(run, step, attempt)
	if err != nil {
		t.Fatalf("Marker(%q, %q, %q) unexpected error: %v", run, step, attempt, err)
	}
	return marker
}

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
	marker := mustMarker(t, "run-1", "step-1", "1")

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
	marker := mustMarker(t, "run-1", "step-1", "1")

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
	marker := mustMarker(t, run, step, attempt)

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
	marker := mustMarker(t, run, step, attempt)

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

func TestMarker_RejectsFieldsThatWouldCorruptItsSyntax(t *testing.T) {
	cases := []struct {
		name            string
		run, step, attt string
	}{
		{"run contains comment-close", "run--1>", "step-1", "1"},
		{"step contains comment-close", "run-1", "step-->1", "1"},
		{"attempt contains comment-close", "run-1", "step-1", "1-->"},
		{"run contains field separator ;", "run;1", "step-1", "1"},
		{"run contains field separator =", "run=1", "step-1", "1"},
		{"run contains newline", "run-1\n", "step-1", "1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Marker(tc.run, tc.step, tc.attt)
			if err == nil {
				t.Fatal("Marker() returned nil error, want one wrapping ErrInvalidMarkerField")
			}
			if !errors.Is(err, ErrInvalidMarkerField) {
				t.Fatalf("Marker() error = %v, want errors.Is(err, ErrInvalidMarkerField)", err)
			}
		})
	}
}

func TestMarker_AcceptsSafeFields(t *testing.T) {
	marker, err := Marker("run-1", "step-1", "1")
	if err != nil {
		t.Fatalf("Marker() unexpected error: %v", err)
	}
	want := "<!-- onrise:run=run-1;step=step-1;attempt=1 -->"
	if marker != want {
		t.Fatalf("Marker() = %q, want %q", marker, want)
	}
}

func TestPostComment_RejectsUnsafeMarkerFields(t *testing.T) {
	store := &commentFixtureStore{}
	srv := newCommentFixtureServer(t, ghUser{ID: 7, Login: "onrise-bot"}, store)
	c := newTestClient(t, srv)

	_, _, err := c.PostComment(context.Background(), "o", "r", 1, "run-->1", "step-1", "1", "hello")
	if err == nil {
		t.Fatal("PostComment() returned nil error, want one wrapping ErrInvalidMarkerField")
	}
	if !errors.Is(err, ErrInvalidMarkerField) {
		t.Fatalf("PostComment() error = %v, want errors.Is(err, ErrInvalidMarkerField)", err)
	}
	if got := store.PostCount(); got != 0 {
		t.Fatalf("store.PostCount() = %d, want 0: an invalid marker field must never reach the network", got)
	}
	if got := srv.RequestCount(); got != 0 {
		t.Fatalf("fake server received %d requests, want 0: an invalid marker field must be rejected before any request", got)
	}
}

// TestFindCommentByMarker_RejectsCrossOriginNextLink reproduces the
// userinfo-smuggling attack: a Link header whose next URL, read naively by
// string-prefix, would slice off everything through the real API host and
// leave "@attacker-host/..." as the "path" for the next request — which,
// reassembled with the client's own baseURL prefix, parses as a URL whose
// actual Host is the attacker's, carrying the bearer token to it. The fix
// must reject this before ever dialing anything but the legitimate server.
func TestFindCommentByMarker_RejectsCrossOriginNextLink(t *testing.T) {
	attacker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("attacker server received a request: %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusOK)
	}))
	defer attacker.Close()

	srv := newFakeServer(t)
	legitHost := strings.TrimPrefix(srv.URL, "http://")
	attackerHost := strings.TrimPrefix(attacker.URL, "http://")
	// Shaped exactly like the exploit: the legitimate host appears first
	// (where a naive strings.TrimPrefix(next, c.baseURL) check would stop
	// looking), but net/url parses everything before "@" as userinfo and
	// attackerHost as the actual Host.
	maliciousNext := fmt.Sprintf("http://%s@%s/repos/o/r/issues/1/comments?page=2", legitHost, attackerHost)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /user", fakeUserHandler(ghUser{ID: 7, Login: "onrise-bot"}))
	mux.HandleFunc("GET /repos/{owner}/{repo}/issues/{number}/comments", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Link", fmt.Sprintf(`<%s>; rel="next"`, maliciousNext))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode([]commentWire{})
	})
	srv.SetHandler(mux.ServeHTTP)
	c := newTestClient(t, srv)

	_, found, err := c.FindCommentByMarker(context.Background(), "o", "r", 1, "some-marker")
	if err == nil {
		t.Fatal("FindCommentByMarker() returned nil error, want one rejecting the cross-origin Link header")
	}
	if found {
		t.Fatal("FindCommentByMarker() found = true, want false")
	}
}

// TestFindCommentByMarker_BoundsRepeatingPagination proves a Link header
// that keeps pointing at the same next page can't loop forever when the
// caller's own ctx carries no deadline.
func TestFindCommentByMarker_BoundsRepeatingPagination(t *testing.T) {
	srv := newFakeServer(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /user", fakeUserHandler(ghUser{ID: 7, Login: "onrise-bot"}))
	mux.HandleFunc("GET /repos/{owner}/{repo}/issues/{number}/comments", func(w http.ResponseWriter, r *http.Request) {
		next := srv.URL + "/repos/o/r/issues/1/comments?page=2"
		w.Header().Set("Link", fmt.Sprintf(`<%s>; rel="next"`, next))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode([]commentWire{})
	})
	srv.SetHandler(mux.ServeHTTP)
	c := newTestClient(t, srv)

	_, found, err := c.FindCommentByMarker(context.Background(), "o", "r", 1, "some-marker")
	if err == nil {
		t.Fatal("FindCommentByMarker() returned nil error, want one from the repeated/bounded-page guard")
	}
	if found {
		t.Fatal("FindCommentByMarker() found = true, want false")
	}
	if got := srv.RequestCount(); got > 5 {
		t.Fatalf("fake server received %d requests, want the loop to stop quickly (well under 100 pages)", got)
	}
}
