package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeUserHandler always responds 200 with user as JSON, for mounting at
// GET /user.
func fakeUserHandler(user ghUser) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(user)
	}
}

// commentFixturePageSize is how many comments commentFixtureStore.handleList
// serves per page, independent of any per_page query parameter the caller
// sends — the fake controls pagination through its own fixed page size.
const commentFixturePageSize = 50

// commentFixtureStore is a small in-test comment store, mounted at
// GET/POST /repos/{owner}/{repo}/issues/{number}/comments, guarded by its
// own mutex so concurrent requests within one test are never a data race.
type commentFixtureStore struct {
	mu       sync.Mutex
	comments []commentWire
	posts    int
}

// PostCount returns how many POSTs handleCreate has served so far.
func (s *commentFixtureStore) PostCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.posts
}

// handleList serves one page of s.comments, keyed by the "page" query
// parameter (1-based, default 1), emitting a Link: <...>; rel="next"
// response header on every page but the last.
func (s *commentFixtureStore) handleList(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()

	page := 1
	if p := r.URL.Query().Get("page"); p != "" {
		if parsed, err := strconv.Atoi(p); err == nil && parsed > 0 {
			page = parsed
		}
	}

	start := (page - 1) * commentFixturePageSize
	if start > len(s.comments) {
		start = len(s.comments)
	}
	end := start + commentFixturePageSize
	if end > len(s.comments) {
		end = len(s.comments)
	}

	if end < len(s.comments) {
		next := fmt.Sprintf("http://%s%s?page=%d", r.Host, r.URL.Path, page+1)
		w.Header().Set("Link", fmt.Sprintf(`<%s>; rel="next"`, next))
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(s.comments[start:end])
}

// handleCreate decodes a posted {"body": "..."}, appends it as a new
// comment and responds with the stored record.
func (s *commentFixtureStore) handleCreate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Body string `json:"body"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	s.mu.Lock()
	rec := commentWire{ID: int64(len(s.comments) + 1), Body: in.Body}
	s.comments = append(s.comments, rec)
	s.posts++
	s.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(rec)
}

// pullFixtureStore is a small in-test pull-request store, mounted at
// GET/POST /repos/{owner}/{repo}/pulls, guarded by its own mutex.
type pullFixtureStore struct {
	mu    sync.Mutex
	prs   []prWire
	posts int
}

// PostCount returns how many POSTs handleCreate has served so far.
func (s *pullFixtureStore) PostCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.posts
}

// handleList filters s.prs by the head ("owner:branch", GitHub's own
// format — only the branch part is compared) and state query parameters,
// the same filter OpenDraftPR's findOpenPR sends.
func (s *pullFixtureStore) handleList(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()

	head := r.URL.Query().Get("head")
	state := r.URL.Query().Get("state")

	matched := make([]prWire, 0, len(s.prs))
	for _, pr := range s.prs {
		if head != "" {
			parts := strings.SplitN(head, ":", 2)
			if pr.Head.Ref != parts[len(parts)-1] {
				continue
			}
		}
		if state != "" && pr.State != state {
			continue
		}
		matched = append(matched, pr)
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(matched)
}

// handleCreate decodes a posted pull-request body, assigns an incrementing
// Number and State "open", appends it and responds with the stored record.
func (s *pullFixtureStore) handleCreate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Title string `json:"title"`
		Body  string `json:"body"`
		Head  string `json:"head"`
		Base  string `json:"base"`
		Draft bool   `json:"draft"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	s.mu.Lock()
	rec := prWire{Number: len(s.prs) + 1, State: "open", Draft: in.Draft}
	rec.Head.Ref = in.Head
	rec.HTMLURL = fmt.Sprintf("https://example.invalid/pull/%d", rec.Number)
	s.prs = append(s.prs, rec)
	s.posts++
	s.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(rec)
}

// fakeServer is a small httptest-based GitHub stand-in shared by this
// package's own tests. Tests install a handler with SetHandler before
// issuing calls; every request received, and when it was received, is
// recorded under a mutex so tests can read them back without racing the
// handler goroutine.
type fakeServer struct {
	URL string

	mu           sync.Mutex
	handler      http.HandlerFunc
	requests     []*http.Request
	requestTimes []time.Time
}

// newFakeServer starts a loopback httptest.Server and returns a *fakeServer
// pointed at it. The server is closed automatically when t ends.
func newFakeServer(t *testing.T) *fakeServer {
	t.Helper()
	fs := &fakeServer{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fs.mu.Lock()
		fs.requests = append(fs.requests, r)
		fs.requestTimes = append(fs.requestTimes, time.Now())
		h := fs.handler
		fs.mu.Unlock()
		if h == nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	fs.URL = srv.URL
	return fs
}

// SetHandler installs h as the handler for every subsequent request.
func (fs *fakeServer) SetHandler(h http.HandlerFunc) {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	fs.handler = h
}

// RequestCount returns how many requests the fake server has received so
// far.
func (fs *fakeServer) RequestCount() int {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return len(fs.requests)
}

// LastRequest returns the most recently received request, or nil if none.
func (fs *fakeServer) LastRequest() *http.Request {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if len(fs.requests) == 0 {
		return nil
	}
	return fs.requests[len(fs.requests)-1]
}

// LastRequestTime returns when the fake server received its most recent
// request, or the zero Time if it has received none.
func (fs *fakeServer) LastRequestTime() time.Time {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if len(fs.requestTimes) == 0 {
		return time.Time{}
	}
	return fs.requestTimes[len(fs.requestTimes)-1]
}

// loopbackOnlyTransport fails the test if any request it carries targets a
// host other than loopback, making AC6's "no real network calls" guarantee
// hold by construction rather than by review alone.
type loopbackOnlyTransport struct {
	t     *testing.T
	inner http.RoundTripper
}

func (rt loopbackOnlyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	switch req.URL.Hostname() {
	case "127.0.0.1", "::1", "localhost":
	default:
		rt.t.Fatalf("test made a request to non-loopback host %q", req.URL.Hostname())
	}
	return rt.inner.RoundTrip(req)
}

// newLoopbackTransport wraps inner (http.DefaultTransport if nil) with
// loopbackOnlyTransport.
func newLoopbackTransport(t *testing.T, inner http.RoundTripper) http.RoundTripper {
	t.Helper()
	if inner == nil {
		inner = http.DefaultTransport
	}
	return loopbackOnlyTransport{t: t, inner: inner}
}

// newTestClient builds a *Client pointed at srv, using the loopback-only
// transport every test in this package shares, with a fixed test token
// unless opts overrides it.
func newTestClient(t *testing.T, srv *fakeServer, opts ...Option) *Client {
	t.Helper()
	base := []Option{
		WithBaseURL(srv.URL),
		WithToken("test-token"),
		WithHTTPClient(&http.Client{Transport: newLoopbackTransport(t, nil)}),
	}
	c, err := New(context.Background(), append(base, opts...)...)
	if err != nil {
		t.Fatalf("New() failed: %v", err)
	}
	return c
}
