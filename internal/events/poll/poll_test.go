package poll

import (
	"context"
	"database/sql"
	"errors"
	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/events"
	"github.com/onrise-factory/runtime/internal/github"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestPollRetriesIssueAfterEnqueueFailure(t *testing.T) {
	home := t.TempDir()
	store, err := events.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(home, "events.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TRIGGER fail_delivery BEFORE INSERT ON deliveries BEGIN SELECT RAISE(FAIL, 'injected enqueue failure'); END`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[{"number":7,"title":"fix","updated_at":"2026-12-20T00:00:00Z"}]`))
	}))
	defer server.Close()
	client, err := github.New(context.Background(), github.WithBaseURL(server.URL), github.WithToken("test"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{Owner: "acme", Repo: "repo", Triggers: []events.Trigger{{Event: events.IssueOpened}}}
	p, err := New(client, store, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.poll(context.Background()); err == nil {
		t.Fatal("poll succeeded despite injected enqueue failure")
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = sql.Open("sqlite", filepath.Join(home, "events.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DROP TRIGGER fail_delivery`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = events.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	p, err = New(client, store, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	e, token, err := store.Pending(context.Background())
	if err != nil || e.Kind != events.IssueOpened || e.ID != "7" {
		t.Fatalf("pending after restart = %+v, %q, %v", e, token, err)
	}
	if err := p.Ack(context.Background(), token); err != nil {
		t.Fatal(err)
	}
	if err := p.poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.Pending(context.Background()); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("duplicate delivery: %v", err)
	}
}

func TestPollUnmatchedIssueStillRecordsObservation(t *testing.T) {
	var calls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		if calls == 1 {
			_, _ = w.Write([]byte(`[{"number":7,"labels":[],"updated_at":"2026-12-20T00:00:00Z"}]`))
			return
		}
		_, _ = w.Write([]byte(`[{"number":7,"labels":[{"name":"ready"}],"updated_at":"2026-12-20T00:01:00Z"}]`))
	}))
	defer server.Close()
	store, err := events.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	client, err := github.New(context.Background(), github.WithBaseURL(server.URL), github.WithToken("test"))
	if err != nil {
		t.Fatal(err)
	}
	p, err := New(client, store, Config{Owner: "acme", Repo: "repo", Triggers: []events.Trigger{{Event: events.IssueLabeled, Filter: map[string]string{"label": "ready"}}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.Pending(context.Background()); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("unmatched first sighting queued: %v", err)
	}
	if err := p.poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	e, _, err := store.Pending(context.Background())
	if err != nil || e.Kind != events.IssueLabeled {
		t.Fatalf("new label delivery = %+v, %v", e, err)
	}
}

func TestPollCatchesUpAfter24Hours(t *testing.T) {
	home := t.TempDir()
	store, err := events.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	since := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	if err := store.SaveCursor("issues:acme/repo", since, "old"); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("since") != since.Format(time.RFC3339) || r.Header.Get("If-None-Match") != "old" {
			t.Errorf("cursor request = %s, %q", r.URL.String(), r.Header.Get("If-None-Match"))
		}
		_, _ = w.Write([]byte(`[{"number":7,"title":"fix","updated_at":"2026-12-20T00:00:00Z"}]`))
	}))
	defer server.Close()
	client, err := github.New(context.Background(), github.WithBaseURL(server.URL), github.WithToken("test"))
	if err != nil {
		t.Fatal(err)
	}
	p, err := New(client, store, Config{Owner: "acme", Repo: "repo", Triggers: []events.Trigger{{Event: events.IssueOpened}}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	event, _, err := p.Next(ctx)
	if err != nil || event.Kind != events.IssueOpened || event.ID != "7" {
		t.Fatalf("Next = %+v, %v", event, err)
	}
}

func TestNewRejectsInvalidInterval(t *testing.T) {
	s, err := events.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	c, err := github.New(context.Background(), github.WithToken("test"))
	if err != nil {
		t.Fatal(err)
	}
	for _, interval := range []time.Duration{29 * time.Second, 61 * time.Second} {
		if _, err := New(c, s, Config{Owner: "acme", Repo: "repo", Interval: interval}); err == nil {
			t.Errorf("New(%v) accepted invalid interval", interval)
		}
	}
}

func TestPoll304NoDelivery(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") != "old" {
			t.Errorf("If-None-Match = %q", r.Header.Get("If-None-Match"))
		}
		w.WriteHeader(http.StatusNotModified)
	}))
	defer server.Close()
	s, err := events.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if err := s.SaveCursor("issues:acme/repo", time.Now().UTC(), "old"); err != nil {
		t.Fatal(err)
	}
	c, err := github.New(context.Background(), github.WithBaseURL(server.URL), github.WithToken("test"))
	if err != nil {
		t.Fatal(err)
	}
	p, err := New(c, s, Config{Owner: "acme", Repo: "repo", Triggers: []events.Trigger{{Event: events.IssueOpened}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Pending(context.Background()); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("304 queued event: %v", err)
	}
}

func TestPollIssueOnlyOnceAcrossLabels(t *testing.T) {
	var calls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		label := "bug"
		if calls > 1 {
			label = "urgent"
		}
		_, _ = w.Write([]byte(`[{"number":7,"title":"fix","labels":[{"name":"` + label + `"}],"updated_at":"2026-12-20T00:00:00Z"}]`))
	}))
	defer server.Close()
	s, err := events.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	c, err := github.New(context.Background(), github.WithBaseURL(server.URL), github.WithToken("test"))
	if err != nil {
		t.Fatal(err)
	}
	p, err := New(c, s, Config{Owner: "acme", Repo: "repo", Triggers: []events.Trigger{{Event: events.IssueOpened}, {Event: events.IssueLabeled}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, token, err := s.Pending(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Ack(context.Background(), token); err != nil {
		t.Fatal(err)
	}
	if err := p.poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Pending(context.Background()); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("second issue delivery = %v", err)
	}
}

type testClock struct {
	mu    sync.Mutex
	now   time.Time
	waits []time.Duration
}

func (c *testClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *testClock) Wait(ctx context.Context, d time.Duration) error {
	c.mu.Lock()
	c.waits = append(c.waits, d)
	c.now = c.now.Add(d)
	c.mu.Unlock()
	return nil
}

func TestPollBackoff(t *testing.T) {
	for _, tc := range []struct {
		name        string
		firstStatus int
		remaining   string
		want        time.Duration
	}{
		{"low remaining", 200, "9", 90 * time.Second}, {"forbidden", 403, "0", 20 * time.Second}, {"too many", 429, "0", 20 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := &testClock{now: time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)}
			var calls int
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if calls == 1 {
					w.Header().Set("X-RateLimit-Limit", "100")
					w.Header().Set("X-RateLimit-Remaining", tc.remaining)
					if tc.firstStatus != 200 {
						w.Header().Set("Retry-After", "20")
						w.WriteHeader(tc.firstStatus)
						return
					}
					_, _ = w.Write([]byte(`[]`))
					return
				}
				_, _ = w.Write([]byte(`[{"number":7,"updated_at":"2026-12-20T00:01:00Z"}]`))
			}))
			defer server.Close()
			s, err := events.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.Close() }()
			c, err := github.New(context.Background(), github.WithBaseURL(server.URL), github.WithToken("test"), github.WithClock(clock.Now, clock.Wait))
			if err != nil {
				t.Fatal(err)
			}
			p, err := New(c, s, Config{Owner: "acme", Repo: "repo", Triggers: []events.Trigger{{Event: events.IssueOpened}}, Clock: clock})
			if err != nil {
				t.Fatal(err)
			}
			e, _, err := p.Next(context.Background())
			if err != nil || e.ID != "7" {
				t.Fatalf("Next = %+v, %v", e, err)
			}
			elapsed := clock.Now().Sub(time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC))
			if elapsed < tc.want {
				t.Fatalf("elapsed = %v, want at least %v", elapsed, tc.want)
			}
		})
	}
}

func TestPollRestartMidBatch(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/repo/issues" {
			t.Errorf("path = %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`[{"number":1,"updated_at":"2026-12-20T00:00:00Z"},{"number":2,"updated_at":"2026-12-20T00:00:00Z"}]`))
	}))
	defer server.Close()
	home := t.TempDir()
	ctx := context.Background()
	client, err := github.New(ctx, github.WithBaseURL(server.URL), github.WithToken("test"))
	if err != nil {
		t.Fatal(err)
	}
	store, err := events.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{Owner: "acme", Repo: "repo", Triggers: []events.Trigger{{Event: events.IssueOpened}}}
	p, err := New(client, store, cfg)
	if err != nil {
		t.Fatal(err)
	}
	first, token, err := p.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Ack(ctx, token); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := events.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()
	p, err = New(client, reopened, cfg)
	if err != nil {
		t.Fatal(err)
	}
	second, secondToken, err := p.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if second.ID == first.ID || secondToken == token {
		t.Fatalf("replayed acked issue: %+v", second)
	}
	if err := p.Ack(ctx, secondToken); err != nil {
		t.Fatal(err)
	}
	if err := p.poll(ctx); err != nil {
		t.Fatal(err)
	}
	if _, _, err := reopened.Pending(ctx); err == nil {
		t.Fatal("duplicate delivery after re-poll")
	}
}

func TestPollTrackedPRCommentsAfterReopen(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/repo/issues":
			_, _ = w.Write([]byte(`[]`))
		case "/repos/acme/repo/issues/7/comments":
			_, _ = w.Write([]byte(`[{"id":9,"body":"please fix","user":{"login":"alice"},"created_at":"2026-12-20T00:00:00Z"}]`))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	defer server.Close()
	home := t.TempDir()
	s, err := events.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Track(events.PR{Owner: "acme", Repo: "repo", Number: 7}, "run-1"); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = events.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	c, err := github.New(context.Background(), github.WithBaseURL(server.URL), github.WithToken("test"))
	if err != nil {
		t.Fatal(err)
	}
	p, err := New(c, s, Config{Owner: "acme", Repo: "repo", Triggers: []events.Trigger{{Event: events.IssueCommentCreated, Filter: map[string]string{"author": "alice"}}}})
	if err != nil {
		t.Fatal(err)
	}
	e, _, err := p.Next(context.Background())
	if err != nil || e.Kind != events.IssueCommentCreated || e.ID != "9" {
		t.Fatalf("Next = %+v, %v", e, err)
	}
}
