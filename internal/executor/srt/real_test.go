package srt

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/executor/host"
)

type realBlobs struct {
	mu     sync.Mutex
	values map[string]string
}

func (b *realBlobs) Put(_ context.Context, key string, r io.Reader) error {
	data, err := io.ReadAll(r)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.values[key] = string(data)
	return err
}
func (b *realBlobs) Get(context.Context, string) (io.ReadCloser, error) { return nil, core.ErrNotFound }
func (b *realBlobs) Exists(context.Context, string) (bool, error)       { return false, nil }
func (b *realBlobs) stderr() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	for key, value := range b.values {
		if strings.HasSuffix(key, "stderr-tail.txt") {
			return value
		}
	}
	return ""
}

func requireRealSRT(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("real srt requires Linux or macOS")
	}
	if _, err := exec.LookPath("srt"); err != nil {
		if os.Getenv("CI") == "true" && runtime.GOOS == "darwin" {
			t.Fatal("real srt required in CI: srt missing")
		}
		t.Skip("real srt missing: srt")
	}
	if err := CheckDependencies(); err != nil {
		if os.Getenv("CI") == "true" && runtime.GOOS == "darwin" {
			t.Fatalf("real srt required in CI: %v", err)
		}
		t.Skipf("real srt missing dependency: %v", err)
	}
}

func realHome(t *testing.T) (string, string) {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(home, "worktrees", "probe")
	for _, dir := range []string{work, filepath.Join(home, "scenarios"), filepath.Join(home, "keys")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("ONRISE_HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "claude-config"))
	return home, work
}

func TestRealSRT_FileAndNetworkIsolation(t *testing.T) {
	requireRealSRT(t)
	home, work := realHome(t)
	outside := filepath.Join(t.TempDir(), "outside")
	caseFile := filepath.Join(home, "scenarios", "case.txt")
	keyFile := filepath.Join(home, "keys", "key.txt")
	for _, path := range []string{caseFile, keyFile} {
		if err := os.WriteFile(path, []byte("fixture-marker"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	uiURL := "http://" + listener.Addr().String()
	allowedURL := "https://example.com/"
	deniedURL := "https://example.org/"
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, allowedURL, nil)
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("allowed HTTP control unavailable: %v", err)
	}
	_ = response.Body.Close()
	var caBundle string
	if runtime.GOOS == "darwin" {
		roots, err := exec.Command("security", "find-certificate", "-a", "-p", "/System/Library/Keychains/SystemRootCertificates.keychain").Output()
		if err != nil || !strings.Contains(string(roots), "-----BEGIN CERTIFICATE-----") {
			t.Fatalf("macOS system root export failed: %v", err)
		}
		caBundle = filepath.Join(work, "system-roots.pem")
		if err := os.WriteFile(caBundle, roots, 0600); err != nil { //nolint:gosec // public system trust anchors in disposable fixture
			t.Fatal(err)
		}
	}
	hostCurlArgs := []string{"--fail", "--silent", "--output", os.DevNull, "--max-time", "5"}
	if caBundle != "" {
		hostCurlArgs = append(hostCurlArgs, "--cacert", caBundle)
	}
	hostCurl := exec.Command("curl", append(hostCurlArgs, allowedURL)...) //nolint:gosec // fixed fixture URL
	if err := hostCurl.Run(); err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			t.Fatalf("host curl HTTPS control: exit=%d", exit.ExitCode())
		} else {
			t.Fatalf("host curl HTTPS control: %T", err)
		}
	} else {
		t.Log("host curl HTTPS control: success")
	}
	response, err = http.Get(uiURL) //nolint:gosec // loopback fixture URL from listener address
	if err != nil {
		t.Fatalf("loopback UI control unavailable: %v", err)
	}
	_ = response.Body.Close()
	probe, err := filepath.Abs("testdata/realprobe/cli.js")
	if err != nil {
		t.Fatal(err)
	}
	resultFile := filepath.Join(work, "result.json")
	launcher := filepath.Join(t.TempDir(), "probe-cli")
	if err := os.WriteFile(launcher, []byte("#!/bin/sh\nexec node "+probe+" \"$@\"\n"), 0700); err != nil { //nolint:gosec // disposable executable fixture
		t.Fatal(err)
	}
	env := append(os.Environ(), "PROBE_WORK_FILE="+filepath.Join(work, "write.txt"), "PROBE_OUTSIDE_FILE="+outside, "PROBE_CASE_FILE="+caseFile, "PROBE_KEY_FILE="+keyFile, "PROBE_ALLOWED_URL="+allowedURL, "PROBE_DENIED_URL="+deniedURL, "PROBE_UI_URL="+uiURL, "PROBE_RESULT_FILE="+resultFile, "PROBE_CA_BUNDLE="+caBundle)
	stored := &realBlobs{values: map[string]string{}}
	executor, err := New(stored, home, []string{"example.com"}, host.WithClaudePath(launcher), host.WithEnv(env), host.WithTimeout(30*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	runCtx, stop := context.WithTimeout(context.Background(), 35*time.Second)
	defer stop()
	step, err := executor.Run(runCtx, core.StepInput{RunID: "probe", StepID: "probe", AttemptID: "one", WorkDir: work, Prompt: "probe"})
	if err != nil {
		t.Fatal(err)
	}
	if step.Status != core.StepSucceeded {
		t.Fatalf("probe step status: %v (exit %d): %s", step.Status, step.ExitCode, stored.stderr())
	}
	data, err := os.ReadFile(resultFile) //nolint:gosec // disposable fixture path
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		WorkWrite       bool `json:"workWrite"`
		OutsideWrite    bool `json:"outsideWrite"`
		CaseRead        bool `json:"caseRead"`
		KeyRead         bool `json:"keyRead"`
		AllowedHTTP     bool `json:"allowedHTTP"`
		DeniedHTTP      bool `json:"deniedHTTP"`
		LoopbackUI      bool `json:"loopbackUI"`
		ProxyConfigured bool `json:"proxyConfigured"`
		CAEnv           struct {
			Node bool `json:"node"`
			SSL  bool `json:"ssl"`
			Curl bool `json:"curl"`
		} `json:"caEnv"`
		Allowed struct {
			OK       bool   `json:"ok"`
			Category string `json:"category"`
			Status   string `json:"status"`
			Verify   string `json:"verify"`
		} `json:"allowed"`
		Direct struct {
			OK       bool   `json:"ok"`
			Category string `json:"category"`
			Status   string `json:"status"`
		} `json:"direct"`
		Denied struct {
			OK       bool   `json:"ok"`
			Category string `json:"category"`
			Status   string `json:"status"`
		} `json:"denied"`
		Loopback struct {
			OK       bool   `json:"ok"`
			Category string `json:"category"`
			Status   string `json:"status"`
		} `json:"loopback"`
	}
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	t.Logf("HTTP diagnosis: proxy=%t caEnv=%+v allowed=%+v denied=%+v direct=%+v loopback=%+v", got.ProxyConfigured, got.CAEnv, got.Allowed, got.Denied, got.Direct, got.Loopback)
	if !got.WorkWrite || got.OutsideWrite || got.CaseRead || got.KeyRead || !got.AllowedHTTP || got.Allowed.Status != "200" || got.Allowed.Verify != "0" || !got.ProxyConfigured || got.Direct.OK || got.DeniedHTTP || got.LoopbackUI {
		t.Fatalf("isolation result: %+v; probe stderr: %s", got, stored.stderr())
	}
	if _, err := os.Stat(filepath.Join(work, "write.txt")); err != nil {
		t.Fatalf("worktree write missing: %v", err)
	}
	if _, err := os.Stat(outside); !os.IsNotExist(err) {
		t.Fatalf("outside write occurred: %v", err)
	}
}
