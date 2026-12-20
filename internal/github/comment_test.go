package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func fastClock() Option {
	now := time.Now()
	return WithClock(func() time.Time { return now }, func(_ context.Context, d time.Duration) error { now = now.Add(d); return nil })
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

func TestValidateMarkerFields_RejectsFieldsThatWouldCorruptMarkerSyntax(t *testing.T) {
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
			err := ValidateMarkerFields(tc.run, tc.step, tc.attt)
			if err == nil {
				t.Fatal("ValidateMarkerFields() returned nil error, want one wrapping ErrInvalidMarkerField")
			}
			if !errors.Is(err, ErrInvalidMarkerField) {
				t.Fatalf("ValidateMarkerFields() error = %v, want errors.Is(err, ErrInvalidMarkerField)", err)
			}
		})
	}
}

func TestValidateMarkerFields_AcceptsSafeFields(t *testing.T) {
	if err := ValidateMarkerFields("run-1", "step-1", "1"); err != nil {
		t.Fatalf("ValidateMarkerFields() unexpected error: %v", err)
	}
}

// TestMarker_ExactFormat pins Marker's documented, error-free contract:
// callers (and the approved Observable contract) rely on this exact
// string, computable independently of this package.
func TestMarker_ExactFormat(t *testing.T) {
	marker := Marker("run-1", "step-1", "1")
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

// lazyPagedCommentsHandler returns a handler that generates perPage
// comments per page on the fly from the requested page number, rather
// than storing every page's comments up front — so a test can reach a
// page number in the thousands without allocating that many fixtures.
// Every page but targetPage is filler with no marker; targetPage's first
// entry carries marker, authored by markerAuthorID. The handler always
// emits a next link, so the chain has no natural end of its own.
func lazyPagedCommentsHandler(marker string, markerAuthorID int64, targetPage, perPage int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		page := 1
		if p := r.URL.Query().Get("page"); p != "" {
			if parsed, err := strconv.Atoi(p); err == nil && parsed > 0 {
				page = parsed
			}
		}

		entries := make([]commentWire, perPage)
		for i := range entries {
			id := int64((page-1)*perPage + i + 1)
			entries[i] = commentWire{ID: id, Body: fmt.Sprintf("comment %d", id), User: ghUser{ID: 111, Login: "someone-else"}}
		}
		if page == targetPage {
			entries[0].Body = marker + "\nfound"
			entries[0].User = ghUser{ID: markerAuthorID, Login: "onrise-bot"}
		}

		next := fmt.Sprintf("http://%s%s?page=%d", r.Host, r.URL.Path, page+1)
		w.Header().Set("Link", fmt.Sprintf(`<%s>; rel="next"`, next))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(entries)
	}
}

// TestFindCommentByMarker_HasNoPageCountLimit proves AC2's "search all
// pages" holds with no fixed page-count ceiling at all: the marker sits on
// page 1200, well past any page-count cap this package has ever had (the
// since-removed 100 and 1000 bounds alike).
func TestFindCommentByMarker_HasNoPageCountLimit(t *testing.T) {
	const targetPage = 1200
	const perPage = 2
	marker := Marker("run-1", "step-1", "1")

	srv := newFakeServer(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /user", fakeUserHandler(ghUser{ID: 7, Login: "onrise-bot"}))
	mux.HandleFunc("GET /repos/{owner}/{repo}/issues/{number}/comments", lazyPagedCommentsHandler(marker, 7, targetPage, perPage))
	srv.SetHandler(mux.ServeHTTP)
	c := newTestClient(t, srv, fastClock())

	comment, found, err := c.FindCommentByMarker(context.Background(), "o", "r", 1, marker)
	if err != nil {
		t.Fatalf("FindCommentByMarker() unexpected error: %v", err)
	}
	if !found {
		t.Fatal("FindCommentByMarker() found = false, want true: the marker is on page 1200, there is no page-count limit")
	}
	wantID := int64((targetPage-1)*perPage + 1)
	if comment.ID != wantID {
		t.Fatalf("comment.ID = %d, want %d", comment.ID, wantID)
	}
}

// TestPostComment_SkipsWithNoPageCountLimit is the same scenario through
// PostComment: the existing marker, however many pages deep, must still
// be found, and no POST made.
func TestPostComment_SkipsWithNoPageCountLimit(t *testing.T) {
	const targetPage = 1200
	const perPage = 2
	run, step, attempt := "run-1", "step-1", "1"
	marker := Marker(run, step, attempt)

	var postCount int32
	srv := newFakeServer(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /user", fakeUserHandler(ghUser{ID: 7, Login: "onrise-bot"}))
	mux.HandleFunc("GET /repos/{owner}/{repo}/issues/{number}/comments", lazyPagedCommentsHandler(marker, 7, targetPage, perPage))
	mux.HandleFunc("POST /repos/{owner}/{repo}/issues/{number}/comments", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&postCount, 1)
		w.WriteHeader(http.StatusCreated)
	})
	srv.SetHandler(mux.ServeHTTP)
	c := newTestClient(t, srv, fastClock())

	comment, created, err := c.PostComment(context.Background(), "o", "r", 1, run, step, attempt, "hello")
	if err != nil {
		t.Fatalf("PostComment() unexpected error: %v", err)
	}
	if created {
		t.Fatal("PostComment() created = true, want false: the marker exists many pages deep, with no page-count limit")
	}
	wantID := int64((targetPage-1)*perPage + 1)
	if comment.ID != wantID {
		t.Fatalf("comment.ID = %d, want %d", comment.ID, wantID)
	}
	if got := atomic.LoadInt32(&postCount); got != 0 {
		t.Fatalf("postCount = %d, want 0", got)
	}
}

// TestFindCommentByMarker_RespectsDefaultSearchTimeout proves an endless,
// never-repeating Link chain (so the cycle guard never fires) still stops,
// via commentSearchTimeout, when the caller's own ctx carries no deadline.
func TestFindCommentByMarker_RespectsDefaultSearchTimeout(t *testing.T) {
	srv := newFakeServer(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /user", fakeUserHandler(ghUser{ID: 7, Login: "onrise-bot"}))
	// targetPage far beyond anything this test could reach in its shortened
	// timeout: the marker is effectively never found, exercising the
	// "endless chain" path rather than a lucky early match.
	mux.HandleFunc("GET /repos/{owner}/{repo}/issues/{number}/comments", lazyPagedCommentsHandler("unused-marker", 7, 1<<30, 1))
	srv.SetHandler(mux.ServeHTTP)
	c := newTestClient(t, srv)

	original := commentSearchTimeout
	commentSearchTimeout = 100 * time.Millisecond
	t.Cleanup(func() { commentSearchTimeout = original })

	start := time.Now()
	_, found, err := c.FindCommentByMarker(context.Background(), "o", "r", 1, "some-marker")
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("FindCommentByMarker() returned nil error, want one from the default search timeout")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("FindCommentByMarker() error = %v, want errors.Is(err, context.DeadlineExceeded)", err)
	}
	if found {
		t.Fatal("FindCommentByMarker() found = true, want false")
	}
	if elapsed > 2*time.Second {
		t.Fatalf("FindCommentByMarker() took %v, want it bounded well under 2s", elapsed)
	}
}

// TestPostComment_DoesNotPostWhenSearchTimesOut is the same endless-chain
// timeout scenario through PostComment: on timeout, it must fail closed
// and never POST.
func TestPostComment_DoesNotPostWhenSearchTimesOut(t *testing.T) {
	var postCount int32
	srv := newFakeServer(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /user", fakeUserHandler(ghUser{ID: 7, Login: "onrise-bot"}))
	mux.HandleFunc("GET /repos/{owner}/{repo}/issues/{number}/comments", lazyPagedCommentsHandler("unused-marker", 7, 1<<30, 1))
	mux.HandleFunc("POST /repos/{owner}/{repo}/issues/{number}/comments", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&postCount, 1)
		w.WriteHeader(http.StatusCreated)
	})
	srv.SetHandler(mux.ServeHTTP)
	c := newTestClient(t, srv)

	original := commentSearchTimeout
	commentSearchTimeout = 100 * time.Millisecond
	t.Cleanup(func() { commentSearchTimeout = original })

	_, created, err := c.PostComment(context.Background(), "o", "r", 1, "run-1", "step-1", "1", "hello")
	if err == nil {
		t.Fatal("PostComment() returned nil error, want one from the default search timeout")
	}
	if created {
		t.Fatal("PostComment() created = true, want false: must fail closed on timeout")
	}
	if got := atomic.LoadInt32(&postCount); got != 0 {
		t.Fatalf("postCount = %d, want 0: PostComment must never POST when the search itself failed", got)
	}
}

// TestFindCommentByMarker_RedactsTokenInCrossOriginLinkError proves the
// same-origin rejection error never echoes the client's own token back,
// even when a hostile Link header's next URL is crafted to contain it
// (userinfo and query string) — every error path this package returns
// must be redacted like an HTTP error, not just the HTTP layer's own.
func TestFindCommentByMarker_RedactsTokenInCrossOriginLinkError(t *testing.T) {
	const token = "super-secret-cross-origin-token" //nolint:gosec // test fixture value, not a real credential

	attacker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("attacker server received a request: %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusOK)
	}))
	defer attacker.Close()

	u, err := url.Parse(attacker.URL)
	if err != nil {
		t.Fatalf("parse attacker.URL: %v", err)
	}
	u.User = url.UserPassword(token, token)
	u.Path = "/repos/o/r/issues/1/comments"
	u.RawQuery = url.Values{"leak": {token}}.Encode()
	maliciousNext := u.String()

	srv := newFakeServer(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /user", fakeUserHandler(ghUser{ID: 7, Login: "onrise-bot"}))
	mux.HandleFunc("GET /repos/{owner}/{repo}/issues/{number}/comments", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Link", fmt.Sprintf(`<%s>; rel="next"`, maliciousNext))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode([]commentWire{})
	})
	srv.SetHandler(mux.ServeHTTP)
	c := newTestClient(t, srv, WithToken(token))

	_, found, err := c.FindCommentByMarker(context.Background(), "o", "r", 1, "some-marker")
	if err == nil {
		t.Fatal("FindCommentByMarker() returned nil error, want one rejecting the cross-origin Link header")
	}
	if found {
		t.Fatal("FindCommentByMarker() found = true, want false")
	}
	assertErrorChainNeverContains(t, err, token)
}

// TestFindCommentByMarker_RedactsTokenInRepeatedPageError is the same
// redaction proof for the repeated-page guard's own error.
func TestFindCommentByMarker_RedactsTokenInRepeatedPageError(t *testing.T) {
	const token = "super-secret-repeated-page-token" //nolint:gosec // test fixture value, not a real credential

	srv := newFakeServer(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /user", fakeUserHandler(ghUser{ID: 7, Login: "onrise-bot"}))
	mux.HandleFunc("GET /repos/{owner}/{repo}/issues/{number}/comments", func(w http.ResponseWriter, r *http.Request) {
		next := srv.URL + "/repos/o/r/issues/1/comments?page=2&leak=" + token
		w.Header().Set("Link", fmt.Sprintf(`<%s>; rel="next"`, next))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode([]commentWire{})
	})
	srv.SetHandler(mux.ServeHTTP)
	c := newTestClient(t, srv, WithToken(token))

	_, found, err := c.FindCommentByMarker(context.Background(), "o", "r", 1, "some-marker")
	if err == nil {
		t.Fatal("FindCommentByMarker() returned nil error, want one from the repeated-page guard")
	}
	if found {
		t.Fatal("FindCommentByMarker() found = true, want false")
	}
	assertErrorChainNeverContains(t, err, token)
}

// assertErrorChainNeverContains fails the test if forbidden appears in
// err's own Error() string or in any error reachable by repeatedly calling
// errors.Unwrap.
func assertErrorChainNeverContains(t *testing.T, err error, forbidden string) {
	t.Helper()
	for wrapped := err; wrapped != nil; wrapped = errors.Unwrap(wrapped) {
		if strings.Contains(wrapped.Error(), forbidden) {
			t.Fatalf("error chain contains the forbidden value %q: %v", forbidden, wrapped)
		}
	}
}
