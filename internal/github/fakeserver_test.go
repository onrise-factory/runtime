package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
