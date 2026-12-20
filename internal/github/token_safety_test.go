package github

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// fullErrorText concatenates err's own Error() string with every error it
// unwraps to, so a check for the token's presence covers the whole chain,
// not just the outermost message.
func fullErrorText(err error) string {
	var sb strings.Builder
	for err != nil {
		sb.WriteString(err.Error())
		sb.WriteString(" | ")
		err = errors.Unwrap(err)
	}
	return sb.String()
}

// assertTokenNeverAppears calls GetIssue against c, requires it to fail,
// and asserts the token appears neither in the full unwrapped error text
// nor in logBuf.
func assertTokenNeverAppears(t *testing.T, c *Client, token string, logBuf *bytes.Buffer) {
	t.Helper()

	_, err := c.GetIssue(context.Background(), "acme", "widget", 1)
	if err == nil {
		t.Fatal("GetIssue() returned nil error, want one for this failure case")
	}

	fullText := fullErrorText(err)
	if strings.Contains(fullText, token) {
		t.Fatalf("error text contains the token: %q", fullText)
	}
	if strings.Contains(logBuf.String(), token) {
		t.Fatalf("log output contains the token: %q", logBuf.String())
	}
}

func TestClient_TokenNeverInErrors(t *testing.T) {
	const token = "distinctive-test-token-zzz" //nolint:gosec // test fixture literal, not a real credential

	t.Run("401", func(t *testing.T) {
		srv := newFakeServer(t)
		srv.SetHandler(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
		})
		var logBuf bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&logBuf, nil))
		c := newTestClient(t, srv, WithToken(token), WithLogger(logger))

		assertTokenNeverAppears(t, c, token, &logBuf)
	})

	t.Run("403 non-rate-limit", func(t *testing.T) {
		srv := newFakeServer(t)
		srv.SetHandler(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusForbidden)
		})
		var logBuf bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&logBuf, nil))
		c := newTestClient(t, srv, WithToken(token), WithLogger(logger))

		assertTokenNeverAppears(t, c, token, &logBuf)
	})

	t.Run("500", func(t *testing.T) {
		srv := newFakeServer(t)
		srv.SetHandler(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		})
		var logBuf bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&logBuf, nil))
		c := newTestClient(t, srv, WithToken(token), WithLogger(logger))

		assertTokenNeverAppears(t, c, token, &logBuf)
	})

	t.Run("network failure", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		closedURL := srv.URL
		srv.Close()

		var logBuf bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&logBuf, nil))
		hc := &http.Client{Transport: newLoopbackTransport(t, nil)}
		c, err := New(context.Background(), WithBaseURL(closedURL), WithToken(token), WithHTTPClient(hc), WithLogger(logger))
		if err != nil {
			t.Fatalf("New() failed: %v", err)
		}

		assertTokenNeverAppears(t, c, token, &logBuf)
	})

	t.Run("network failure where the transport error itself contains the token", func(t *testing.T) {
		// Simulates a bug elsewhere (e.g. the token ending up in the request
		// URL) by using a base URL that embeds the token: http.Client wraps
		// any RoundTripper error in a *url.Error whose URL field is the
		// request's URL, so this makes the token appear deep in the error
		// chain's text even though the client never puts it there itself.
		srv := newFakeServer(t)
		baseURL := srv.URL + "/" + token

		var logBuf bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&logBuf, nil))
		hc := &http.Client{Transport: newLoopbackTransport(t, failingRoundTripper{})}
		c, err := New(context.Background(), WithBaseURL(baseURL), WithToken(token), WithHTTPClient(hc), WithLogger(logger))
		if err != nil {
			t.Fatalf("New() failed: %v", err)
		}

		_, getErr := c.GetIssue(context.Background(), "acme", "widget", 1)
		if getErr == nil {
			t.Fatal("GetIssue() returned nil error, want one for this failure case")
		}

		// Walk every level the error exposes via errors.Unwrap, checking
		// each one's own Error() text, not just the top-level message.
		for level, err := 0, error(getErr); err != nil; level++ {
			if strings.Contains(err.Error(), token) {
				t.Fatalf("error chain level %d contains the token: %q", level, err.Error())
			}
			err = errors.Unwrap(err)
		}
		if strings.Contains(logBuf.String(), token) {
			t.Fatalf("log output contains the token: %q", logBuf.String())
		}
	})
}

// failingRoundTripper always fails without making any real connection.
// http.Client wraps its error in a *url.Error carrying the request's own
// URL, which is how a token embedded in the URL (rather than only the
// Authorization header) would otherwise leak into the error chain.
type failingRoundTripper struct{}

func (failingRoundTripper) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("simulated transport failure")
}
