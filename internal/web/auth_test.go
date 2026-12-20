package web_test

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/onrise-factory/runtime/internal/config"
	"github.com/onrise-factory/runtime/internal/web"
)

func newTokenStore(t *testing.T) *config.TokenStore {
	t.Helper()
	store, err := config.LoadTokenStore(config.WithHome(t.TempDir()))
	if err != nil {
		t.Fatalf("config.LoadTokenStore: %v", err)
	}
	return store
}

func newAuthServer(t *testing.T, store *config.TokenStore) (srv *httptest.Server, nextCalled *bool) {
	t.Helper()
	called := false
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	})
	srv = httptest.NewServer(web.AuthMiddleware(store)(next))
	t.Cleanup(srv.Close)
	return srv, &called
}

func TestAuthMiddleware_RejectsRequestWithoutCredential(t *testing.T) {
	store := newTokenStore(t)
	srv, called := newAuthServer(t, store)

	resp, err := srv.Client().Get(srv.URL + "/")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("status = %d, want %d", resp.StatusCode, http.StatusUnauthorized)
	}
	if *called {
		t.Error("next was called, want it never reached")
	}

	body := make([]byte, 512)
	n, _ := resp.Body.Read(body)
	if got := string(body[:n]); got != `{"error":"unauthorized"}`+"\n" {
		t.Errorf("body = %q, want %q", got, `{"error":"unauthorized"}`+"\n")
	}
}

func TestAuthMiddleware_AcceptsValidHeaderCredential(t *testing.T) {
	store := newTokenStore(t)
	tok, err := store.Token()
	if err != nil {
		t.Fatalf("Token: %v", err)
	}
	srv, called := newAuthServer(t, store)

	req, err := http.NewRequest(http.MethodGet, srv.URL+"/", nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+tok)

	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		t.Errorf("status = %d, want %d", resp.StatusCode, http.StatusOK)
	}
	if !*called {
		t.Error("next was not called, want it reached")
	}
}

func TestAuthMiddleware_AcceptsValidQueryCredential(t *testing.T) {
	store := newTokenStore(t)
	tok, err := store.Token()
	if err != nil {
		t.Fatalf("Token: %v", err)
	}
	srv, called := newAuthServer(t, store)

	resp, err := srv.Client().Get(srv.URL + "/?" + web.TokenQueryParam + "=" + tok)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		t.Errorf("status = %d, want %d", resp.StatusCode, http.StatusOK)
	}
	if !*called {
		t.Error("next was not called, want it reached")
	}
}

func TestAuthMiddleware_RejectsInvalidHeaderDoesNotFallBackToQuery(t *testing.T) {
	store := newTokenStore(t)
	tok, err := store.Token()
	if err != nil {
		t.Fatalf("Token: %v", err)
	}
	srv, called := newAuthServer(t, store)

	req, err := http.NewRequest(http.MethodGet, srv.URL+"/?"+web.TokenQueryParam+"="+tok, nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("Authorization", "Bearer wrong-value")

	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("status = %d, want %d (a malformed/wrong header must not fall back to the correct query param)", resp.StatusCode, http.StatusUnauthorized)
	}
	if *called {
		t.Error("next was called, want it never reached")
	}
}

func TestAuthMiddleware_StaleTokenRejectedAfterFileRecreated(t *testing.T) {
	dir := t.TempDir()
	store, err := config.LoadTokenStore(config.WithHome(dir))
	if err != nil {
		t.Fatalf("config.LoadTokenStore: %v", err)
	}
	t1, err := store.Token()
	if err != nil {
		t.Fatalf("Token (first): %v", err)
	}

	if err := os.Remove(filepath.Join(dir, "token")); err != nil {
		t.Fatalf("Remove token file: %v", err)
	}
	t2, err := store.Token()
	if err != nil {
		t.Fatalf("Token (after removal): %v", err)
	}
	if t2 == t1 {
		t.Fatal("Token did not change after removal; test setup invalid")
	}

	srv, _ := newAuthServer(t, store)

	resp1, err := srv.Client().Get(srv.URL + "/?" + web.TokenQueryParam + "=" + t1)
	if err != nil {
		t.Fatalf("Get (stale): %v", err)
	}
	defer func() { _ = resp1.Body.Close() }()
	if resp1.StatusCode != http.StatusUnauthorized {
		t.Errorf("status (stale t1) = %d, want %d", resp1.StatusCode, http.StatusUnauthorized)
	}

	resp2, err := srv.Client().Get(srv.URL + "/?" + web.TokenQueryParam + "=" + t2)
	if err != nil {
		t.Fatalf("Get (current): %v", err)
	}
	defer func() { _ = resp2.Body.Close() }()
	if resp2.StatusCode != http.StatusOK {
		t.Errorf("status (current t2) = %d, want %d", resp2.StatusCode, http.StatusOK)
	}
}

func TestAuthMiddleware_NeverLogsToken(t *testing.T) {
	store := newTokenStore(t)
	tok, err := store.Token()
	if err != nil {
		t.Fatalf("Token: %v", err)
	}

	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))
	prev := slog.Default()
	slog.SetDefault(logger)
	t.Cleanup(func() { slog.SetDefault(prev) })

	srv, _ := newAuthServer(t, store)

	// missing credential
	resp1, err := srv.Client().Get(srv.URL + "/")
	if err != nil {
		t.Fatalf("Get (missing): %v", err)
	}
	body1 := readAll(t, resp1)
	assertNoTokenLeakWeb(t, "missing credential", tok, nil, buf.Bytes(), body1)

	// wrong credential
	resp2, err := srv.Client().Get(srv.URL + "/?" + web.TokenQueryParam + "=wrong-value")
	if err != nil {
		t.Fatalf("Get (wrong): %v", err)
	}
	body2 := readAll(t, resp2)
	assertNoTokenLeakWeb(t, "wrong credential", tok, nil, buf.Bytes(), body2)
}

func readAll(t *testing.T, resp *http.Response) []byte {
	t.Helper()
	defer func() { _ = resp.Body.Close() }()
	buf := make([]byte, 4096)
	n, _ := resp.Body.Read(buf)
	return buf[:n]
}

// assertNoTokenLeakWeb is auth_test.go's own copy of
// internal/config/token_test.go's assertNoTokenLeak: package web_test
// cannot import that package's internal test helpers, so this is a
// short local duplicate rather than a shared helper package.
func assertNoTokenLeakWeb(t *testing.T, label, tokenHex string, err error, captured ...[]byte) {
	t.Helper()
	if tokenHex == "" {
		return
	}
	for _, data := range captured {
		if bytes.Contains(data, []byte(tokenHex)) {
			t.Errorf("%s: captured output contains the token", label)
		}
	}
	if err != nil && bytes.Contains([]byte(err.Error()), []byte(tokenHex)) {
		t.Errorf("%s: error message contains the token", label)
	}
}

func TestAuthMiddleware_RejectsEmptyAuthorizationHeaderDoesNotFallBackToQuery(t *testing.T) {
	store := newTokenStore(t)
	tok, err := store.Token()
	if err != nil {
		t.Fatalf("Token: %v", err)
	}
	srv, called := newAuthServer(t, store)

	req, err := http.NewRequest(http.MethodGet, srv.URL+"/?"+web.TokenQueryParam+"="+tok, nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("Authorization", "")

	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("status = %d, want %d (a present-but-empty Authorization header must not fall back to a valid query param)", resp.StatusCode, http.StatusUnauthorized)
	}
	if *called {
		t.Error("next was called, want it never reached")
	}
}
