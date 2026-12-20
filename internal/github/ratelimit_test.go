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
		var requestReceived time.Time
		srv.SetHandler(func(w http.ResponseWriter, r *http.Request) {
			requestReceived = time.Now()
			w.Header().Set("Retry-After", "30")
			w.WriteHeader(http.StatusTooManyRequests)
		})
		c := newTestClient(t, srv)

		_, err := c.GetIssue(context.Background(), "acme", "widget", 1)

		var rlErr *RateLimitError
		if !errors.As(err, &rlErr) {
			t.Fatalf("GetIssue() error = %v, want *RateLimitError", err)
		}
		wantReset := requestReceived.Add(30 * time.Second)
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
}
