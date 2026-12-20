package github

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestListIssuesConditional304(t *testing.T) {
	var calls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/repos/acme/repo/issues" || r.URL.Query().Get("since") != "2026-12-19T00:00:00Z" {
			t.Errorf("request URL = %s", r.URL.String())
		}
		if calls == 2 {
			if r.Header.Get("If-None-Match") != "v1" {
				t.Errorf("If-None-Match = %q", r.Header.Get("If-None-Match"))
			}
			w.WriteHeader(304)
			return
		}
		w.Header().Set("ETag", "v1")
		w.Header().Set("X-RateLimit-Limit", "100")
		w.Header().Set("X-RateLimit-Remaining", "9")
		_, _ = w.Write([]byte(`[{"number":1,"title":"first"}]`))
	}))
	defer server.Close()
	client, err := New(context.Background(), WithBaseURL(server.URL), WithToken("test"))
	if err != nil {
		t.Fatal(err)
	}
	since := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	first, err := client.ListIssues(context.Background(), "acme", "repo", since, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Items) != 1 || first.ETag != "v1" || first.Remaining != 9 {
		t.Fatalf("first page = %+v", first)
	}
	second, err := client.ListIssues(context.Background(), "acme", "repo", since, first.ETag)
	if err != nil {
		t.Fatal(err)
	}
	if !second.NotModified || len(second.Items) != 0 {
		t.Fatalf("304 page = %+v", second)
	}
}

func TestClientThrottleAcrossCalls(t *testing.T) {
	var mu sync.Mutex
	now := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	clockNow := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	wait := func(ctx context.Context, d time.Duration) error { mu.Lock(); now = now.Add(d); mu.Unlock(); return nil }
	var sent []time.Time
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent = append(sent, clockNow())
		_, _ = w.Write([]byte(`{"number":1}`))
	}))
	defer server.Close()
	c, err := New(context.Background(), WithBaseURL(server.URL), WithToken("test"), WithClock(clockNow, wait))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := c.GetIssue(context.Background(), "acme", "repo", 1); err != nil {
			t.Fatal(err)
		}
	}
	if len(sent) != 2 || sent[1].Sub(sent[0]) < time.Second {
		t.Fatalf("request times = %v", sent)
	}
}

func TestListCommentsConditional304(t *testing.T) {
	var calls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/repos/acme/repo/issues/7/comments" || r.URL.Query().Get("since") != "2026-12-19T00:00:00Z" {
			t.Errorf("URL = %s", r.URL.String())
		}
		if calls == 2 {
			if r.Header.Get("If-None-Match") != "c1" {
				t.Errorf("If-None-Match = %q", r.Header.Get("If-None-Match"))
			}
			w.WriteHeader(304)
			return
		}
		w.Header().Set("ETag", "c1")
		_, _ = w.Write([]byte(`[{"id":2,"body":"hello","user":{"login":"alice"}}]`))
	}))
	defer server.Close()
	c, err := New(context.Background(), WithBaseURL(server.URL), WithToken("test"))
	if err != nil {
		t.Fatal(err)
	}
	since := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	a, err := c.ListComments(context.Background(), "acme", "repo", 7, since, "")
	if err != nil || len(a.Items) != 1 || a.ETag != "c1" {
		t.Fatalf("first = %+v, %v", a, err)
	}
	b, err := c.ListComments(context.Background(), "acme", "repo", 7, since, a.ETag)
	if err != nil || !b.NotModified || len(b.Items) != 0 {
		t.Fatalf("second = %+v, %v", b, err)
	}
}
