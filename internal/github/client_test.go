package github

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestRequest_SendsJSONBodyAndReturnsHeaders(t *testing.T) {
	srv := newFakeServer(t)
	type echoBody struct {
		Name string `json:"name"`
	}
	srv.SetHandler(func(w http.ResponseWriter, r *http.Request) {
		var in echoBody
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Fatalf("decode request body: %v", err)
		}
		w.Header().Set("X-Custom-Header", "custom-value")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(in)
	})
	c := newTestClient(t, srv)

	var out echoBody
	headers, err := c.request(context.Background(), http.MethodPost, "/echo", echoBody{Name: "hello"}, &out)
	if err != nil {
		t.Fatalf("request() unexpected error: %v", err)
	}
	if out.Name != "hello" {
		t.Fatalf("out.Name = %q, want %q", out.Name, "hello")
	}
	if got := headers.Get("X-Custom-Header"); got != "custom-value" {
		t.Fatalf("headers.Get(X-Custom-Header) = %q, want %q", got, "custom-value")
	}
}

func TestDo_StillWorksThroughRequest(t *testing.T) {
	srv := newFakeServer(t)
	srv.SetHandler(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"number":42,"title":"hi","body":"b","state":"open","html_url":"u"}`))
	})
	c := newTestClient(t, srv)

	issue, err := c.GetIssue(context.Background(), "o", "r", 42)
	if err != nil {
		t.Fatalf("GetIssue() unexpected error: %v", err)
	}
	if issue.Number != 42 || issue.Title != "hi" {
		t.Fatalf("GetIssue() = %+v, want Number=42 Title=hi", issue)
	}
}

// deadlineCapture records the deadline present on the outgoing request's
// context, then performs the real round trip via http.DefaultTransport.
type deadlineCapture struct {
	deadline time.Time
	ok       bool
}

func (d *deadlineCapture) RoundTrip(req *http.Request) (*http.Response, error) {
	d.deadline, d.ok = req.Context().Deadline()
	return http.DefaultTransport.RoundTrip(req)
}

func TestClient_DoAppliesAuthContextAndTimeout(t *testing.T) {
	t.Run("sends bearer token from WithToken", func(t *testing.T) {
		srv := newFakeServer(t)
		srv.SetHandler(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		})
		c := newTestClient(t, srv, WithToken("secret-token"))

		if err := c.do(context.Background(), http.MethodGet, "/ping", nil); err != nil {
			t.Fatalf("do() unexpected error: %v", err)
		}
		// Read back the request fakeServer already recorded under its own
		// mutex, rather than a bare variable the handler goroutine wrote.
		gotAuth := srv.LastRequest().Header.Get("Authorization")
		if gotAuth != "Bearer secret-token" {
			t.Fatalf("Authorization header = %q, want %q", gotAuth, "Bearer secret-token")
		}
	})

	t.Run("default timeout is 30s", func(t *testing.T) {
		srv := newFakeServer(t)
		srv.SetHandler(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		})
		capture := &deadlineCapture{}
		hc := &http.Client{Transport: newLoopbackTransport(t, capture)}
		c, err := New(context.Background(), WithBaseURL(srv.URL), WithToken("t"), WithHTTPClient(hc))
		if err != nil {
			t.Fatalf("New() failed: %v", err)
		}

		start := time.Now()
		if err := c.do(context.Background(), http.MethodGet, "/ping", nil); err != nil {
			t.Fatalf("do() unexpected error: %v", err)
		}
		if !capture.ok {
			t.Fatal("request context had no deadline")
		}
		got := capture.deadline.Sub(start)
		if got < 29*time.Second || got > 31*time.Second {
			t.Fatalf("deadline ~%v from start, want ~30s", got)
		}
	})

	t.Run("WithTimeout overrides default and fails on deadline exceeded", func(t *testing.T) {
		srv := newFakeServer(t)
		srv.SetHandler(func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(200 * time.Millisecond)
			w.WriteHeader(http.StatusOK)
		})
		c := newTestClient(t, srv, WithTimeout(50*time.Millisecond))

		err := c.do(context.Background(), http.MethodGet, "/ping", nil)
		if err == nil {
			t.Fatal("do() returned nil error, want one wrapping context.DeadlineExceeded")
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("do() error = %v, want errors.Is(err, context.DeadlineExceeded)", err)
		}
	})
}

func TestClient_DoLimitsResponseBodySize(t *testing.T) {
	srv := newFakeServer(t)
	oversized := strings.Repeat("a", maxResponseBodyBytes+10)
	srv.SetHandler(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"value":"` + oversized + `"}`))
	})
	c := newTestClient(t, srv)

	var out struct {
		Value string `json:"value"`
	}
	err := c.do(context.Background(), http.MethodGet, "/big", &out)
	if err == nil {
		t.Fatal("do() returned nil error, want one for a response body over the size limit")
	}
}
