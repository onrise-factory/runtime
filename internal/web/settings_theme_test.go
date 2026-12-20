package web_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/onrise-factory/runtime/internal/config"
	"github.com/onrise-factory/runtime/internal/web"
)

// newTestStore builds a *config.Store over a fresh t.TempDir() and
// returns that directory alongside it, so a test can read
// config.yaml's raw bytes directly (bypassing the Store's own
// parsing) to prove the on-disk file is untouched.
func newTestStore(t *testing.T) (*config.Store, string) {
	t.Helper()
	dir := t.TempDir()
	store, err := config.Load(config.WithHome(dir))
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	return store, dir
}

// readConfigBytes reads config.yaml's raw bytes from dir, for a
// byte-for-byte unchanged assertion that doesn't go through the
// Store's own YAML parsing (which could mask a corrupt write that
// still happens to parse to the same Theme value).
func readConfigBytes(t *testing.T, dir string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "config.yaml")) //nolint:gosec // test-only: path built from t.TempDir(), no attacker-controlled input
	if err != nil {
		t.Fatalf("ReadFile config.yaml: %v", err)
	}
	return data
}

type themeBody struct {
	Theme string `json:"theme"`
	Mode  string `json:"mode"`
}

type errorBody struct {
	Error string `json:"error"`
}

func decodeTheme(t *testing.T, rec *httptest.ResponseRecorder) themeBody {
	t.Helper()
	var body themeBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode theme body %q: %v", rec.Body.String(), err)
	}
	return body
}

func decodeError(t *testing.T, rec *httptest.ResponseRecorder) errorBody {
	t.Helper()
	var body errorBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body %q: %v", rec.Body.String(), err)
	}
	return body
}

func TestGetThemeHandler_ReturnsStoredTheme(t *testing.T) {
	store, _ := newTestStore(t)
	handler := web.NewGetThemeHandler(store)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/settings/theme", nil)
	handler(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; body: %s", rec.Code, http.StatusOK, rec.Body)
	}
	got := decodeTheme(t, rec)
	if got.Theme != config.ThemeOnrise || got.Mode != config.ModeSystem {
		t.Errorf("body = %+v, want {%q, %q}", got, config.ThemeOnrise, config.ModeSystem)
	}
}

func TestGetThemeHandler_WrongMethodReturns405(t *testing.T) {
	store, _ := newTestStore(t)
	handler := web.NewGetThemeHandler(store)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/settings/theme", nil)
	handler(rec, req)

	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusMethodNotAllowed)
	}
	if allow := rec.Header().Get("Allow"); allow != http.MethodGet {
		t.Errorf("Allow header = %q, want %q", allow, http.MethodGet)
	}
	body := decodeError(t, rec)
	if body.Error == "" {
		t.Error("error body is empty")
	}
}

func TestPutThemeHandler_KnownValueWritesAndEchoes(t *testing.T) {
	store, _ := newTestStore(t)
	putHandler := web.NewPutThemeHandler(store)
	getHandler := web.NewGetThemeHandler(store)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/api/v1/settings/theme", strings.NewReader(`{"theme":"onrise","mode":"dark"}`))
	putHandler(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; body: %s", rec.Code, http.StatusOK, rec.Body)
	}
	got := decodeTheme(t, rec)
	if got.Theme != config.ThemeOnrise || got.Mode != config.ModeDark {
		t.Errorf("body = %+v, want {%q, %q}", got, config.ThemeOnrise, config.ModeDark)
	}

	getRec := httptest.NewRecorder()
	getReq := httptest.NewRequest(http.MethodGet, "/api/v1/settings/theme", nil)
	getHandler(getRec, getReq)
	after := decodeTheme(t, getRec)
	if after.Mode != config.ModeDark {
		t.Errorf("GET after PUT: mode = %q, want %q", after.Mode, config.ModeDark)
	}
}

func TestPutThemeHandler_UnknownThemeReturns400(t *testing.T) {
	store, dir := newTestStore(t)
	handler := web.NewPutThemeHandler(store)

	before, err := store.Theme()
	if err != nil {
		t.Fatalf("Theme: %v", err)
	}
	beforeBytes := readConfigBytes(t, dir)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/api/v1/settings/theme", strings.NewReader(`{"theme":"nonexistent","mode":"dark"}`))
	handler(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d; body: %s", rec.Code, http.StatusBadRequest, rec.Body)
	}
	body := decodeError(t, rec)
	if body.Error == "" {
		t.Error("error body is empty")
	}

	after, err := store.Theme()
	if err != nil {
		t.Fatalf("Theme: %v", err)
	}
	if after != before {
		t.Errorf("theme changed: before %+v, after %+v", before, after)
	}
	if afterBytes := readConfigBytes(t, dir); !bytes.Equal(afterBytes, beforeBytes) {
		t.Errorf("config.yaml bytes changed: before %q, after %q", beforeBytes, afterBytes)
	}
}

func TestPutThemeHandler_UnknownModeReturns400(t *testing.T) {
	store, dir := newTestStore(t)
	handler := web.NewPutThemeHandler(store)

	before, err := store.Theme()
	if err != nil {
		t.Fatalf("Theme: %v", err)
	}
	beforeBytes := readConfigBytes(t, dir)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/api/v1/settings/theme", strings.NewReader(`{"theme":"onrise","mode":"nonexistent"}`))
	handler(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d; body: %s", rec.Code, http.StatusBadRequest, rec.Body)
	}
	body := decodeError(t, rec)
	if body.Error == "" {
		t.Error("error body is empty")
	}

	after, err := store.Theme()
	if err != nil {
		t.Fatalf("Theme: %v", err)
	}
	if after != before {
		t.Errorf("theme changed: before %+v, after %+v", before, after)
	}
	if afterBytes := readConfigBytes(t, dir); !bytes.Equal(afterBytes, beforeBytes) {
		t.Errorf("config.yaml bytes changed: before %q, after %q", beforeBytes, afterBytes)
	}
}

func TestPutThemeHandler_MalformedJSONReturns400(t *testing.T) {
	store, dir := newTestStore(t)
	handler := web.NewPutThemeHandler(store)

	before, err := store.Theme()
	if err != nil {
		t.Fatalf("Theme: %v", err)
	}
	beforeBytes := readConfigBytes(t, dir)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/api/v1/settings/theme", strings.NewReader(`{"theme":`))
	handler(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d; body: %s", rec.Code, http.StatusBadRequest, rec.Body)
	}
	body := decodeError(t, rec)
	if body.Error == "" {
		t.Error("error body is empty")
	}

	after, err := store.Theme()
	if err != nil {
		t.Fatalf("Theme: %v", err)
	}
	if after != before {
		t.Errorf("theme changed: before %+v, after %+v", before, after)
	}
	if afterBytes := readConfigBytes(t, dir); !bytes.Equal(afterBytes, beforeBytes) {
		t.Errorf("config.yaml bytes changed: before %q, after %q", beforeBytes, afterBytes)
	}
}

func TestPutThemeHandler_TrailingDataReturns400(t *testing.T) {
	store, dir := newTestStore(t)
	handler := web.NewPutThemeHandler(store)
	beforeBytes := readConfigBytes(t, dir)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/api/v1/settings/theme", strings.NewReader(`{"theme":"onrise","mode":"dark"}garbage`))
	handler(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d; body: %s", rec.Code, http.StatusBadRequest, rec.Body)
	}
	if afterBytes := readConfigBytes(t, dir); !bytes.Equal(afterBytes, beforeBytes) {
		t.Errorf("config.yaml bytes changed: before %q, after %q", beforeBytes, afterBytes)
	}
}

func TestPutThemeHandler_UnknownFieldReturns400(t *testing.T) {
	store, dir := newTestStore(t)
	handler := web.NewPutThemeHandler(store)
	beforeBytes := readConfigBytes(t, dir)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/api/v1/settings/theme", strings.NewReader(`{"theme":"onrise","mode":"dark","extra":"x"}`))
	handler(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d; body: %s", rec.Code, http.StatusBadRequest, rec.Body)
	}
	if afterBytes := readConfigBytes(t, dir); !bytes.Equal(afterBytes, beforeBytes) {
		t.Errorf("config.yaml bytes changed: before %q, after %q", beforeBytes, afterBytes)
	}
}

func TestPutThemeHandler_OversizedBodyReturns400(t *testing.T) {
	store, dir := newTestStore(t)
	handler := web.NewPutThemeHandler(store)
	beforeBytes := readConfigBytes(t, dir)

	huge := `{"theme":"onrise","mode":"` + strings.Repeat("x", 8192) + `"}`
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/api/v1/settings/theme", strings.NewReader(huge))
	handler(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d; body: %s", rec.Code, http.StatusBadRequest, rec.Body)
	}
	if afterBytes := readConfigBytes(t, dir); !bytes.Equal(afterBytes, beforeBytes) {
		t.Errorf("config.yaml bytes changed: before %q, after %q", beforeBytes, afterBytes)
	}
}

func TestPutThemeHandler_WrongMethodReturns405(t *testing.T) {
	store, _ := newTestStore(t)
	handler := web.NewPutThemeHandler(store)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/settings/theme", nil)
	handler(rec, req)

	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusMethodNotAllowed)
	}
	if allow := rec.Header().Get("Allow"); allow != http.MethodPut {
		t.Errorf("Allow header = %q, want %q", allow, http.MethodPut)
	}
}

func TestPutThemeHandler_ConcurrentPUTs(t *testing.T) {
	store, _ := newTestStore(t)
	handler := web.NewPutThemeHandler(store)

	modes := []string{config.ModeLight, config.ModeDark, config.ModeSystem}
	const n = 20

	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(mode string) {
			defer wg.Done()
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPut, "/api/v1/settings/theme", strings.NewReader(`{"theme":"onrise","mode":"`+mode+`"}`))
			handler(rec, req)
			if rec.Code != http.StatusOK {
				t.Errorf("status = %d, want %d; body: %s", rec.Code, http.StatusOK, rec.Body)
			}
		}(modes[i%len(modes)])
	}
	wg.Wait()

	final, err := store.Theme()
	if err != nil {
		t.Fatalf("Theme: %v", err)
	}
	found := false
	for _, m := range modes {
		if final.Mode == m {
			found = true
		}
	}
	if !found {
		t.Errorf("final Theme.Mode = %q, want one of %v", final.Mode, modes)
	}
}
