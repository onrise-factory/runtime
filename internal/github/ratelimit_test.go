package github

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"testing"
	"time"
)

func TestDo_RateLimit_Cases(t *testing.T) {
	t.Run("403 with X-RateLimit-Remaining 0 and X-RateLimit-Reset", func(t *testing.T) {
		resetAt := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
		srv := newFakeServer(t)
		srv.SetHandler(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(resetAt.Unix(), 10))
			w.WriteHeader(http.StatusForbidden)
		})
		c := newTestClient(t, srv)

		_, err := c.GetIssue(context.Background(), "acme", "widget", 1)

		var rlErr *RateLimitError
		if !errors.As(err, &rlErr) {
			t.Fatalf("GetIssue() error = %v, want *RateLimitError", err)
		}
		if !rlErr.Reset.Equal(resetAt) {
			t.Fatalf("RateLimitError.Reset = %v, want %v", rlErr.Reset, resetAt)
		}
		if got := srv.RequestCount(); got != 1 {
			t.Fatalf("fake server received %d requests, want exactly 1", got)
		}
	})

	t.Run("429 with Retry-After seconds", func(t *testing.T) {
		srv := newFakeServer(t)
		srv.SetHandler(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", "30")
			w.WriteHeader(http.StatusTooManyRequests)
		})
		c := newTestClient(t, srv)

		_, err := c.GetIssue(context.Background(), "acme", "widget", 1)

		var rlErr *RateLimitError
		if !errors.As(err, &rlErr) {
			t.Fatalf("GetIssue() error = %v, want *RateLimitError", err)
		}
		// fakeServer already recorded the receipt time under its own
		// mutex, rather than a bare variable the handler goroutine wrote.
		wantReset := srv.LastRequestTime().Add(30 * time.Second)
		if diff := rlErr.Reset.Sub(wantReset); diff < -2*time.Second || diff > 2*time.Second {
			t.Fatalf("RateLimitError.Reset = %v, want ~%v", rlErr.Reset, wantReset)
		}
		if got := srv.RequestCount(); got != 1 {
			t.Fatalf("fake server received %d requests, want exactly 1", got)
		}
	})

	t.Run("429 with Retry-After HTTP date", func(t *testing.T) {
		resetAt := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
		srv := newFakeServer(t)
		srv.SetHandler(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", resetAt.Format(http.TimeFormat))
			w.WriteHeader(http.StatusTooManyRequests)
		})
		c := newTestClient(t, srv)

		_, err := c.GetIssue(context.Background(), "acme", "widget", 1)

		var rlErr *RateLimitError
		if !errors.As(err, &rlErr) {
			t.Fatalf("GetIssue() error = %v, want *RateLimitError", err)
		}
		if !rlErr.Reset.Equal(resetAt) {
			t.Fatalf("RateLimitError.Reset = %v, want %v", rlErr.Reset, resetAt)
		}
		if got := srv.RequestCount(); got != 1 {
			t.Fatalf("fake server received %d requests, want exactly 1", got)
		}
	})

	t.Run("non-rate-limit 500 is a StatusError", func(t *testing.T) {
		srv := newFakeServer(t)
		srv.SetHandler(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		})
		c := newTestClient(t, srv)

		_, err := c.GetIssue(context.Background(), "acme", "widget", 1)

		var statusErr *StatusError
		if !errors.As(err, &statusErr) {
			t.Fatalf("GetIssue() error = %v, want *StatusError", err)
		}
		if statusErr.StatusCode != http.StatusInternalServerError {
			t.Fatalf("StatusError.StatusCode = %d, want %d", statusErr.StatusCode, http.StatusInternalServerError)
		}
		if got := srv.RequestCount(); got != 1 {
			t.Fatalf("fake server received %d requests, want exactly 1", got)
		}
	})

	t.Run("403 with Retry-After alone", func(t *testing.T) {
		srv := newFakeServer(t)
		srv.SetHandler(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", "15")
			w.WriteHeader(http.StatusForbidden)
		})
		c := newTestClient(t, srv)

		_, err := c.GetIssue(context.Background(), "acme", "widget", 1)

		var rlErr *RateLimitError
		if !errors.As(err, &rlErr) {
			t.Fatalf("GetIssue() error = %v, want *RateLimitError", err)
		}
		wantReset := srv.LastRequestTime().Add(15 * time.Second)
		if diff := rlErr.Reset.Sub(wantReset); diff < -2*time.Second || diff > 2*time.Second {
			t.Fatalf("RateLimitError.Reset = %v, want ~%v", rlErr.Reset, wantReset)
		}
		if got := srv.RequestCount(); got != 1 {
			t.Fatalf("fake server received %d requests, want exactly 1", got)
		}
	})

	t.Run("429 with X-RateLimit-Reset alone", func(t *testing.T) {
		resetAt := time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)
		srv := newFakeServer(t)
		srv.SetHandler(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(resetAt.Unix(), 10))
			w.WriteHeader(http.StatusTooManyRequests)
		})
		c := newTestClient(t, srv)

		_, err := c.GetIssue(context.Background(), "acme", "widget", 1)

		var rlErr *RateLimitError
		if !errors.As(err, &rlErr) {
			t.Fatalf("GetIssue() error = %v, want *RateLimitError", err)
		}
		if !rlErr.Reset.Equal(resetAt) {
			t.Fatalf("RateLimitError.Reset = %v, want %v", rlErr.Reset, resetAt)
		}
		if got := srv.RequestCount(); got != 1 {
			t.Fatalf("fake server received %d requests, want exactly 1", got)
		}
	})

	t.Run("both X-RateLimit-Reset and Retry-After present, X-RateLimit-Reset wins", func(t *testing.T) {
		resetAt := time.Date(2026, 7, 8, 9, 10, 11, 0, time.UTC)
		srv := newFakeServer(t)
		srv.SetHandler(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(resetAt.Unix(), 10))
			w.Header().Set("Retry-After", "999")
			w.WriteHeader(http.StatusForbidden)
		})
		c := newTestClient(t, srv)

		_, err := c.GetIssue(context.Background(), "acme", "widget", 1)

		var rlErr *RateLimitError
		if !errors.As(err, &rlErr) {
			t.Fatalf("GetIssue() error = %v, want *RateLimitError", err)
		}
		if !rlErr.Reset.Equal(resetAt) {
			t.Fatalf("RateLimitError.Reset = %v, want the X-RateLimit-Reset value %v, not a Retry-After-derived one", rlErr.Reset, resetAt)
		}
		if got := srv.RequestCount(); got != 1 {
			t.Fatalf("fake server received %d requests, want exactly 1", got)
		}
	})

	t.Run("403 with neither shape is a StatusError", func(t *testing.T) {
		srv := newFakeServer(t)
		srv.SetHandler(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusForbidden)
		})
		c := newTestClient(t, srv)

		_, err := c.GetIssue(context.Background(), "acme", "widget", 1)

		var statusErr *StatusError
		if !errors.As(err, &statusErr) {
			t.Fatalf("GetIssue() error = %v, want *StatusError", err)
		}
		if statusErr.StatusCode != http.StatusForbidden {
			t.Fatalf("StatusError.StatusCode = %d, want %d", statusErr.StatusCode, http.StatusForbidden)
		}
		if got := srv.RequestCount(); got != 1 {
			t.Fatalf("fake server received %d requests, want exactly 1", got)
		}
	})

	t.Run("Retry-After large enough to overflow is not mistaken for a valid rate limit", func(t *testing.T) {
		srv := newFakeServer(t)
		srv.SetHandler(func(w http.ResponseWriter, r *http.Request) {
			// math.MaxInt64 seconds: parses fine as an int64, but
			// multiplying by time.Second to build a time.Duration
			// overflows, so this must not silently produce a bogus
			// *RateLimitError.Reset.
			w.Header().Set("Retry-After", "9223372036854775807")
			w.WriteHeader(http.StatusTooManyRequests)
		})
		c := newTestClient(t, srv)

		_, err := c.GetIssue(context.Background(), "acme", "widget", 1)

		var statusErr *StatusError
		if !errors.As(err, &statusErr) {
			t.Fatalf("GetIssue() error = %v, want *StatusError for an overflowing Retry-After", err)
		}
		if statusErr.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("StatusError.StatusCode = %d, want %d", statusErr.StatusCode, http.StatusTooManyRequests)
		}
		if got := srv.RequestCount(); got != 1 {
			t.Fatalf("fake server received %d requests, want exactly 1", got)
		}
	})

	t.Run("429 with neither shape is a StatusError", func(t *testing.T) {
		srv := newFakeServer(t)
		srv.SetHandler(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusTooManyRequests)
		})
		c := newTestClient(t, srv)

		_, err := c.GetIssue(context.Background(), "acme", "widget", 1)

		var statusErr *StatusError
		if !errors.As(err, &statusErr) {
			t.Fatalf("GetIssue() error = %v, want *StatusError", err)
		}
		if statusErr.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("StatusError.StatusCode = %d, want %d", statusErr.StatusCode, http.StatusTooManyRequests)
		}
		if got := srv.RequestCount(); got != 1 {
			t.Fatalf("fake server received %d requests, want exactly 1", got)
		}
	})
}
