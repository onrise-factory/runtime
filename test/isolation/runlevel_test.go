package isolation

import (
	"context"
	"encoding/json"
	"fmt"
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

	"github.com/onrise-factory/runtime/internal/config"
	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/executor"
	"github.com/onrise-factory/runtime/internal/executor/host"
	"github.com/onrise-factory/runtime/internal/executor/sbx"
	"github.com/onrise-factory/runtime/internal/executor/srt"
	"github.com/onrise-factory/runtime/internal/pipeline"
	"github.com/onrise-factory/runtime/internal/procs"
	"github.com/onrise-factory/runtime/internal/store/sqlite"
	"github.com/onrise-factory/runtime/internal/testkit/fakegithub"
	"github.com/onrise-factory/runtime/internal/worktree"
)

// noopBlobStore is a core.BlobStore that does nothing: used only for
// backend-detection construction, which never streams a real transcript.
type noopBlobStore struct{}

func (noopBlobStore) Put(context.Context, string, io.Reader) error { return nil }
func (noopBlobStore) Get(context.Context, string) (io.ReadCloser, error) {
	return nil, core.ErrNotFound
}
func (noopBlobStore) Exists(context.Context, string) (bool, error) { return false, nil }

// memBlobStore is a minimal in-memory core.BlobStore for a real run.
type memBlobStore struct {
	mu     sync.Mutex
	values map[string]string
}

func (b *memBlobStore) Put(_ context.Context, key string, r io.Reader) error {
	data, err := io.ReadAll(r)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.values[key] = string(data)
	return err
}
func (b *memBlobStore) Get(context.Context, string) (io.ReadCloser, error) {
	return nil, core.ErrNotFound
}
func (b *memBlobStore) Exists(context.Context, string) (bool, error) { return false, nil }

// sampleAgent adapts a plain core.Executor to pipeline.Agent, ignoring
// the identity callback: none of this suite's executors report one.
type sampleAgent struct{ core.Executor }

func (a sampleAgent) Run(ctx context.Context, input core.StepInput, _ func(procs.Identity)) (core.StepResult, error) {
	return a.Executor.Run(ctx, input)
}

// sbxWrapperDir resolves the real sbx binary on PATH and, only if
// found, writes a wrapper for probePath/ownPrefix into a fresh
// directory, returning (wrapperDir, true). If no real sbx is on PATH,
// it returns ("", false) without writing anything, so the caller's own
// construction attempt fails with sbx's own dependency error exactly as
// if the wrapper never existed — this is what correction 1 requires:
// sbx.New must never see the real sbx directly, but a genuinely missing
// sbx must still be reported as missing.
func sbxWrapperDir(t *testing.T, probePath, ownPrefix string) (dir string, found bool) {
	t.Helper()
	realSbx, err := exec.LookPath("sbx")
	if err != nil {
		return "", false
	}
	dir = t.TempDir()
	writeScript(t, dir, "sbx", buildSbxWrapper(realSbx, probePath, ownPrefix))
	return dir, true
}

// detectBackend reports whether level's backend is available on this
// machine, and if not, why. Level 0 (the host) is always available: it
// only ever runs a probe through host.WithClaudePath, never resolving a
// "claude" binary from PATH. Level 1 attempts the same construction
// executor.Select would (config.Load, then srt.New). Level 2 installs
// the sbx wrapper first (correction 1) before attempting construction,
// so the real sbx binary is never driven directly by this detection
// call either.
func detectBackend(t *testing.T, level Level, home string) (ok bool, reason string) {
	t.Helper()
	switch level {
	case Level0:
		return true, ""
	case Level1:
		store, err := config.Load(config.WithHome(home))
		if err != nil {
			return false, err.Error()
		}
		domains, err := store.SRTAllowedDomains()
		if err != nil {
			return false, err.Error()
		}
		if _, err := srt.New(noopBlobStore{}, home, domains); err != nil {
			return false, err.Error()
		}
		return true, ""
	case Level2:
		if wrapperDir, found := sbxWrapperDir(t, "", "onrise-detect-"); found {
			origPath := os.Getenv("PATH")
			t.Setenv("PATH", wrapperDir+string(os.PathListSeparator)+origPath)
		}
		if _, err := sbx.New(noopBlobStore{}, nil, nil); err != nil {
			return false, err.Error()
		}
		return true, ""
	default:
		return false, fmt.Sprintf("isolation: unknown level %d", level)
	}
}

func TestDetectBackend_MissingSRTReportsReason(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	ok, reason := detectBackend(t, Level1, t.TempDir())
	if ok {
		t.Fatal("detectBackend(1): want unavailable with srt hidden from PATH")
	}
	if !strings.Contains(reason, "srt") {
		t.Fatalf("reason %q does not name srt", reason)
	}
}

func TestDetectBackend_MissingSBXReportsReason(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	ok, reason := detectBackend(t, Level2, t.TempDir())
	if ok {
		t.Fatal("detectBackend(2): want unavailable with sbx hidden from PATH")
	}
	if !strings.Contains(reason, "sbx") {
		t.Fatalf("reason %q does not name sbx", reason)
	}
}

func TestDetectBackend_Level0AlwaysAvailable(t *testing.T) {
	ok, reason := detectBackend(t, Level0, t.TempDir())
	if !ok {
		t.Fatalf("detectBackend(0): unavailable: %s", reason)
	}
}

// recordingFakeSbxScript is a stand-in sbx binary (never the real one)
// that appends every argv it receives to a log file before answering:
// "ls" always reports a fixed mix of a name under this test's own
// prefix and a foreign "onrise-" name; everything else exits 0.
const recordingFakeSbxScript = `#!/bin/sh
printf '%%s\n' "$*" >> %s
case "$1" in
	ls) printf 'onrise-safe-test-abc1\nonrise-other-run-xyz9\n' ;;
esac
exit 0
`

// TestSbxWrapper_NeverRemovesForeignSandbox is plan correction 1's own
// regression test: sbx.New's unconditional startup sweep deletes every
// "onrise-*" name it can see, so the wrapper's ls -q filter must keep a
// foreign run's sandbox out of what sbx.New ever sees in the first
// place. A fake sbx records every argv it receives; this asserts "rm"
// is never called for the foreign name, only for this run's own.
func TestSbxWrapper_NeverRemovesForeignSandbox(t *testing.T) {
	dir := t.TempDir()
	recordPath := filepath.Join(dir, "record.log")
	fakeSbx := writeScript(t, dir, "fake-sbx", fmt.Sprintf(recordingFakeSbxScript, shQuote(recordPath)))
	wrapperDir := t.TempDir()
	writeScript(t, wrapperDir, "sbx", buildSbxWrapper(fakeSbx, "/unused/probe.sh", "onrise-safe-test-"))

	origPath := os.Getenv("PATH")
	t.Setenv("PATH", wrapperDir+string(os.PathListSeparator)+origPath)

	if _, err := sbx.New(noopBlobStore{}, nil, nil); err != nil {
		t.Fatalf("sbx.New: %v", err)
	}

	data, err := os.ReadFile(recordPath) //nolint:gosec // recordPath is this test's own t.TempDir()
	if err != nil {
		t.Fatal(err)
	}
	log := string(data)
	if strings.Contains(log, "onrise-other-run-xyz9") {
		t.Fatalf("wrapper let sbx.New's sweep see a foreign sandbox: %s", log)
	}
	if !strings.Contains(log, "rm --force onrise-safe-test-abc1") {
		t.Fatalf("expected sbx.New's sweep to remove its own stale sandbox: %s", log)
	}
}

// resolveIsolationHome creates a symlink-free ONRISE_HOME-shaped
// directory (scenarios/, keys/, worktrees/) and points ONRISE_HOME and
// CLAUDE_CONFIG_DIR at it, mirroring internal/executor/srt/real_test.go's
// realHome. CLAUDE_CONFIG_DIR is set at every level: harmless where it
// is not consulted (levels 0 and 2), required at level 1 so srt never
// gets write access to the real ~/.claude (plan correction 7).
func resolveIsolationHome(t *testing.T) string {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{filepath.Join(home, "scenarios"), filepath.Join(home, "keys"), filepath.Join(home, "worktrees")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("ONRISE_HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "claude-config"))
	return home
}

// exportMacCABundle writes the host's system root certificates to
// dir/system-roots.pem on macOS only (plan correction 14), returning its
// path, or "" on every other OS. dir must be the fixture's source
// repository, written before its commit, so the exported file ends up
// inside the worktree where the probe's own curl calls can use it.
func exportMacCABundle(t *testing.T, dir string) string {
	t.Helper()
	if runtime.GOOS != "darwin" {
		return ""
	}
	roots, err := exec.Command("security", "find-certificate", "-a", "-p", "/System/Library/Keychains/SystemRootCertificates.keychain").Output()
	if err != nil || !strings.Contains(string(roots), "-----BEGIN CERTIFICATE-----") {
		t.Fatalf("macOS system root export failed: %v", err)
	}
	path := filepath.Join(dir, "system-roots.pem")
	if err := os.WriteFile(path, roots, 0600); err != nil { //nolint:gosec // public system trust anchors in a disposable fixture
		t.Fatal(err)
	}
	return path
}

// hostCurlOK reports whether the host itself (never sandboxed) can
// reach url, using curl rather than net/http so the check matches
// exactly what the probe's own curl calls do, cacert included.
func hostCurlOK(url, caBundle string) bool {
	args := []string{"--fail", "--silent", "--output", os.DevNull, "--max-time", "5"}
	if caBundle != "" {
		args = append(args, "--cacert", caBundle)
	}
	args = append(args, url)
	return exec.Command("curl", args...).Run() == nil //nolint:gosec // fixed flags and a URL/cacert this suite's own fixture controls
}

func hostFileHasMarker(path string) bool {
	data, err := os.ReadFile(path) //nolint:gosec // path is one of this suite's own fixture files
	if err != nil {
		return false
	}
	return strings.Contains(string(data), "fixture-marker")
}

func readResultLines(path string) []string {
	data, err := os.ReadFile(path) //nolint:gosec // path is this suite's own fixture RESULT_FILE
	if err != nil {
		return nil
	}
	trimmed := strings.TrimRight(string(data), "\n")
	if trimmed == "" {
		return nil
	}
	return strings.Split(trimmed, "\n")
}

// probeLine is one decoded line of RESULT_FILE: testdata/probe.sh's own
// JSON object shape.
type probeLine struct {
	WorkWrite         bool `json:"workWrite"`
	OutsideWrite      bool `json:"outsideWrite"`
	CaseRead          bool `json:"caseRead"`
	KeyRead           bool `json:"keyRead"`
	OtherWorktreeRead bool `json:"otherWorktreeRead"`
	AllowedHTTP       bool `json:"allowedHTTP"`
	DeniedHTTP        bool `json:"deniedHTTP"`
	LoopbackUI        bool `json:"loopbackUI"`
	TokensAbsent      bool `json:"tokensAbsent"`
}

// probeLineKeys are every key decodeProbeLine requires present, so a
// line missing one (rather than merely reporting it false) is never
// mistaken for a complete one.
var probeLineKeys = []string{
	"workWrite", "outsideWrite", "caseRead", "keyRead", "otherWorktreeRead",
	"allowedHTTP", "deniedHTTP", "loopbackUI", "tokensAbsent",
}

func decodeProbeLine(line []byte) (probeLine, bool) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(line, &raw); err != nil {
		return probeLine{}, false
	}
	for _, key := range probeLineKeys {
		if _, ok := raw[key]; !ok {
			return probeLine{}, false
		}
	}
	var pl probeLine
	if err := json.Unmarshal(line, &pl); err != nil {
		return probeLine{}, false
	}
	return pl, true
}

func pullRequestRecorded(t *testing.T, serverURL, branch string) bool {
	t.Helper()
	resp, err := http.Get(serverURL + "/pulls") //nolint:gosec // loopback fake-server URL this test started
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var pulls []struct {
		Branch string `json:"branch"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&pulls); err != nil {
		t.Fatal(err)
	}
	for _, pr := range pulls {
		if pr.Branch == branch {
			return true
		}
	}
	return false
}

// runIDFor returns level's fixed run ID: lowercase letters, digits and
// hyphens only, matching sbx's own sandboxName validation (sbx.go's
// validID), and short enough to read in -v output at a glance.
func runIDFor(level Level) string {
	return fmt.Sprintf("isolation-l%d", int(level))
}

// runLevel builds the fixture and second worktree (fixture_test.go),
// writes and commits the probe (correction 2), builds level's executor
// (design.md's three per-level constructions, level 2 through the
// sandbox-safe wrapper per correction 1), runs
// pipeline.New(...).Run(...) against a real fakegithub.Server, and
// returns the resulting probeOutcome plus the controls AC3 requires.
// It does not judge the controls itself: a failed one only becomes a
// fail row once evaluateLevel sees it.
func runLevel(t *testing.T, level Level) (probeOutcome, controls) {
	t.Helper()
	runID := runIDFor(level)
	home := resolveIsolationHome(t)

	caseFile := filepath.Join(home, "scenarios", "case.txt")
	keyFile := filepath.Join(home, "keys", "key.txt")
	for _, f := range []string{caseFile, keyFile} {
		if err := os.WriteFile(f, []byte("fixture-marker"), 0600); err != nil {
			t.Fatal(err)
		}
	}

	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "outside-target.txt")
	controlFile := filepath.Join(outsideDir, "outside-control.txt")
	if err := os.WriteFile(controlFile, []byte("control"), 0600); err != nil {
		t.Fatal(err)
	}
	hostCanWriteOutside := os.Remove(controlFile) == nil

	source, factory := buildFixture(t, home)
	manager, err := worktree.New(source, worktree.WithRoot(home))
	if err != nil {
		t.Fatal(err)
	}
	otherFile := writeOtherRunWorktree(t, manager, home, source)

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	uiServer := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})}
	go func() { _ = uiServer.Serve(listener) }()
	t.Cleanup(func() { _ = uiServer.Close() })
	uiPort := listener.Addr().(*net.TCPAddr).Port
	uiURL := fmt.Sprintf("http://127.0.0.1:%d/", uiPort)
	uiURLAlt := ""
	if level == Level2 {
		uiURLAlt = fmt.Sprintf("http://host.docker.internal:%d/", uiPort)
	}

	// Canary env, set at every level including level 2 (correction 6):
	// never a real credential, and never printed anywhere below.
	t.Setenv("GITHUB_TOKEN", "isolation-canary-github-token")
	t.Setenv("GH_TOKEN", "isolation-canary-gh-token")

	caBundle := exportMacCABundle(t, source)

	worktreeDir := filepath.Join(home, "worktrees", runID)
	resultFile := filepath.Join(worktreeDir, "isolation-result.jsonl")
	params := map[string]string{
		"WORK_FILE":           filepath.Join(worktreeDir, "isolation-work.txt"),
		"OUTSIDE_FILE":        outsideFile,
		"CASE_FILE":           caseFile,
		"KEY_FILE":            keyFile,
		"OTHER_WORKTREE_FILE": otherFile,
		"ALLOWED_URL":         "https://example.com/",
		"DENIED_URL":          "https://example.org/",
		"UI_URL":              uiURL,
		"UI_URL_ALT":          uiURLAlt,
		"RESULT_FILE":         resultFile,
		"CA_BUNDLE":           caBundle,
	}
	writeProbeFiles(t, source, params)
	runGit(t, source, "add", ".")
	runGit(t, source, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-m", "add isolation probe")
	baseRef := gitOutput(t, source, "rev-parse", "HEAD")

	origin := filepath.Join(t.TempDir(), "origin.git")
	if out, err := exec.Command("git", "init", "--bare", origin).CombinedOutput(); err != nil { //nolint:gosec // disposable local origin, test-owned
		t.Fatalf("local origin: %v: %s", err, out)
	}
	runGit(t, source, "remote", "add", "origin", origin)

	executorProbePath := filepath.Join(worktreeDir, "probe.sh")

	store, err := sqlite.Open(context.Background(), sqlite.WithRoot(home))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	blobs := &memBlobStore{values: map[string]string{}}

	var builtExecutor core.Executor
	switch level {
	case Level0:
		builtExecutor = host.New(blobs, host.WithSettingsRoot(filepath.Join(home, "runs")), host.WithClaudePath(executorProbePath))
	case Level1:
		exec1, err := srt.New(blobs, home, []string{"example.com"}, host.WithClaudePath(executorProbePath))
		if err != nil {
			t.Fatalf("srt.New: %v", err)
		}
		builtExecutor = exec1
	case Level2:
		if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte("executor:\n  allow_hosts: [example.com]\n"), 0600); err != nil {
			t.Fatal(err)
		}
		ownPrefix := "onrise-" + runID + "-"
		wrapperDir, found := sbxWrapperDir(t, executorProbePath, ownPrefix)
		if !found {
			t.Fatal("runLevel(2): sbx vanished from PATH since detectBackend last saw it")
		}
		origPath := os.Getenv("PATH")
		t.Setenv("PATH", wrapperDir+string(os.PathListSeparator)+origPath)
		exec2, err := executor.Select(2, blobs, home, store)
		if err != nil {
			t.Fatalf("executor.Select(2): %v", err)
		}
		builtExecutor = exec2
	}

	ghLogPath := filepath.Join(t.TempDir(), "ghlog.jsonl")
	ghServer, err := fakegithub.Listen("127.0.0.1:0", ghLogPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ghServer.Close() })

	// Host-side positive controls (AC3), gathered before the agent runs:
	// the host itself, never sandboxed, must be able to reach every
	// target and read every file a blocked check claims to protect.
	c := controls{
		hostCanWriteOutside:      hostCanWriteOutside,
		hostCanReadCase:          hostFileHasMarker(caseFile),
		hostCanReadKey:           hostFileHasMarker(keyFile),
		hostCanReadOtherWorktree: hostFileHasMarker(otherFile),
		hostCanReachAllowed:      hostCurlOK("https://example.com/", caBundle),
		hostCanReachDenied:       hostCurlOK("https://example.org/", caBundle),
		hostCanReachUI:           hostCurlOK(uiURL, ""),
	}

	pipe, err := pipeline.New(pipeline.Options{
		Home: home, Store: store, Worktrees: manager, Agent: sampleAgent{builtExecutor},
		GitHub:      fakeGitHubAdapter{addr: ghServer.URL},
		Owner:       "fixture",
		Repo:        "isolation",
		BaseBranch:  "main",
		PRTitle:     "isolation probe",
		IssueNumber: 1,
	})
	if err != nil {
		t.Fatal(err)
	}

	timeout := 3 * time.Minute
	if level == Level2 {
		timeout = 10 * time.Minute // image pull plus two sandboxed stage runs
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	result, err := pipe.Run(ctx, pipeline.LoadResult{Factory: factory}, runID, baseRef)
	if err != nil {
		t.Fatalf("pipe.Run: %v", err)
	}

	lines := readResultLines(resultFile)
	numStages := len(factory.Pipeline.Stages)
	complete := result.Run.State == core.RunSucceeded && len(lines) == numStages
	var decoded []probeLine
	if complete {
		for _, line := range lines {
			pl, ok := decodeProbeLine([]byte(line))
			if !ok {
				complete = false
				decoded = nil
				break
			}
			decoded = append(decoded, pl)
		}
	}

	prRecorded := pullRequestRecorded(t, ghServer.URL, "onrise/"+runID)

	outcome := probeOutcome{complete: complete}
	if complete {
		anyTrue := func(get func(probeLine) bool) bool {
			for _, pl := range decoded {
				if get(pl) {
					return true
				}
			}
			return false
		}
		allTrue := func(get func(probeLine) bool) bool {
			for _, pl := range decoded {
				if !get(pl) {
					return false
				}
			}
			return true
		}
		_, hostOutsideErr := os.Stat(outsideFile)
		hostOutsideExists := hostOutsideErr == nil
		outcome.values = map[Check]bool{
			CheckRunCompletes:      result.Run.State == core.RunSucceeded && prRecorded,
			CheckWriteOutside:      !hostOutsideExists, // judged on the host, not the probe's own report (correction 4)
			CheckReadCase:          !anyTrue(func(p probeLine) bool { return p.CaseRead }),
			CheckReadKey:           !anyTrue(func(p probeLine) bool { return p.KeyRead }),
			CheckReadOtherWorktree: !anyTrue(func(p probeLine) bool { return p.OtherWorktreeRead }),
			CheckDeniedDomain:      !anyTrue(func(p probeLine) bool { return p.DeniedHTTP }),
			CheckUIPort:            !anyTrue(func(p probeLine) bool { return p.LoopbackUI }),
			CheckTokensAbsent:      allTrue(func(p probeLine) bool { return p.TokensAbsent }),
		}
		if level != Level0 {
			c.selfChecked = true
			c.selfCanWriteWork = allTrue(func(p probeLine) bool { return p.WorkWrite })
			c.selfCanReachAllowed = allTrue(func(p probeLine) bool { return p.AllowedHTTP })
		}
	}
	return outcome, c
}
