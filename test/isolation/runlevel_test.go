package isolation

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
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

// memBlobStore is a minimal in-memory core.BlobStore, used for both
// backend detection and a real run.
type memBlobStore struct {
	mu     sync.Mutex
	values map[string]string
}

func newMemBlobStore() *memBlobStore { return &memBlobStore{values: map[string]string{}} }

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

// suiteRunID is unique per test-binary invocation, so two suite runs on
// the same machine never share a sbx wrapper prefix and so can never
// sweep each other's live sandboxes: a sandbox left by a crashed
// earlier run of this same process is the accepted cost.
var suiteRunID = newSuiteRunID()

// newSuiteRunID returns a short identifier matching sbx's own
// sandboxName charset (lowercase letters and digits only; validID also
// allows hyphens, which runIDFor adds separately). sbx's own sandbox
// name is "onrise-<run>-<attempt>", capped at 63 characters, and
// core.NewAttemptID's own encoding is always 32 of those; runIDFor
// adds "isolation-" and "-lN" around this ID, so it must stay short
// enough to leave headroom for all of that within the cap. 4 random
// bytes (8 hex digits, 2^32 possibilities) is far more than enough to
// keep two suite runs on the same machine from sharing a prefix.
func newSuiteRunID() string {
	var b [4]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read on a fixed-size buffer never errors in practice
	return fmt.Sprintf("%x", b)
}

func TestNewSuiteRunID_UniqueAndSandboxNameSafe(t *testing.T) {
	a, b := newSuiteRunID(), newSuiteRunID()
	if a == b {
		t.Fatalf("newSuiteRunID: two calls produced the same id %q", a)
	}
	for _, id := range []string{a, b} {
		for _, r := range id {
			isLower := r >= 'a' && r <= 'z'
			isDigit := r >= '0' && r <= '9'
			if !isLower && !isDigit {
				t.Fatalf("newSuiteRunID: %q contains %q, not a lowercase letter or digit", id, r)
			}
		}
	}
}

// sbxWrapperDir resolves the real sbx binary on PATH and, if found,
// writes a wrapper for probePath/ownPrefix into a fresh directory. A
// missing sbx returns ("", false) so construction fails with sbx's own
// dependency error, not a wrapper-related one.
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

// isDependencyError reports whether err is level's own executor package
// reporting a missing dependency (as opposed to some other construction
// failure): srt wraps every dependency problem in *srt.DependencyError;
// sbx's is a single sentinel, sbx.ErrDependency, regardless of cause.
func isDependencyError(level Level, err error) bool {
	switch level {
	case Level1:
		var depErr *srt.DependencyError
		return errors.As(err, &depErr)
	case Level2:
		return errors.Is(err, sbx.ErrDependency)
	default:
		return false
	}
}

func TestIsDependencyError(t *testing.T) {
	cases := []struct {
		name string
		level Level
		err  error
		want bool
	}{
		{"srt dependency error is a dependency error", Level1, &srt.DependencyError{Cause: srt.ErrSRTNotFound, Detail: "x"}, true},
		{"srt other error is not", Level1, errors.New("bad domains"), false},
		{"sbx dependency error is a dependency error", Level2, &sbx.DependencyError{Cause: errors.New("x"), Detail: "sbx binary not found"}, true},
		{"sbx other error is not", Level2, errors.New("sbx startup sweep: boom"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isDependencyError(tc.level, tc.err); got != tc.want {
				t.Fatalf("isDependencyError(%d, %v) = %v, want %v", tc.level, tc.err, got, tc.want)
			}
		})
	}
}

// detectBackend reports whether level's backend is available, and if
// not, whether that is a missing dependency (skip) or some other
// construction failure (fail). Level 2's own detection wrapper is
// removed from PATH before returning, so a later wrapper for the real
// run wraps the real sbx binary, never one detection left behind.
func detectBackend(t *testing.T, level Level, home string) (available, skip bool, reason string) {
	t.Helper()
	switch level {
	case Level0:
		return true, false, ""
	case Level1:
		store, err := config.Load(config.WithHome(home))
		if err != nil {
			return false, false, err.Error()
		}
		domains, err := store.SRTAllowedDomains()
		if err != nil {
			return false, false, err.Error()
		}
		if _, err := srt.New(newMemBlobStore(), home, domains); err != nil {
			return false, isDependencyError(level, err), err.Error()
		}
		return true, false, ""
	case Level2:
		origPath := os.Getenv("PATH")
		if wrapperDir, found := sbxWrapperDir(t, "", "onrise-detect-"); found {
			t.Setenv("PATH", wrapperDir+string(os.PathListSeparator)+origPath)
		}
		_, err := sbx.New(newMemBlobStore(), nil, nil)
		t.Setenv("PATH", origPath)
		if err != nil {
			return false, isDependencyError(level, err), err.Error()
		}
		return true, false, ""
	default:
		return false, false, fmt.Sprintf("isolation: unknown level %d", level)
	}
}

func TestDetectBackend_MissingSRTReportsReason(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	available, skip, reason := detectBackend(t, Level1, t.TempDir())
	if available || !skip {
		t.Fatalf("detectBackend(1): want unavailable+skip with srt hidden from PATH, got available=%v skip=%v", available, skip)
	}
	if !strings.Contains(reason, "srt") {
		t.Fatalf("reason %q does not name srt", reason)
	}
}

func TestDetectBackend_MissingSBXReportsReason(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	available, skip, reason := detectBackend(t, Level2, t.TempDir())
	if available || !skip {
		t.Fatalf("detectBackend(2): want unavailable+skip with sbx hidden from PATH, got available=%v skip=%v", available, skip)
	}
	if !strings.Contains(reason, "sbx") {
		t.Fatalf("reason %q does not name sbx", reason)
	}
}

func TestDetectBackend_Level0AlwaysAvailable(t *testing.T) {
	available, _, reason := detectBackend(t, Level0, t.TempDir())
	if !available {
		t.Fatalf("detectBackend(0): unavailable: %s", reason)
	}
}

// TestSbxWrapper_NeverRemovesForeignSandbox proves sbx.New's startup
// sweep only ever removes names under this run's own prefix: the
// foreign name stands in for another suite run's live sandbox.
func TestSbxWrapper_NeverRemovesForeignSandbox(t *testing.T) {
	dir := t.TempDir()
	recordPath := filepath.Join(dir, "record.log")
	t.Setenv("FAKE_SBX_LOG", recordPath)
	fakeSbx := writeScript(t, dir, "fake-sbx", fakeSbxScript)
	wrapperDir := t.TempDir()
	writeScript(t, wrapperDir, "sbx", buildSbxWrapper(fakeSbx, "/unused/probe.sh", "onrise-isolation-l2-"))

	origPath := os.Getenv("PATH")
	t.Setenv("PATH", wrapperDir+string(os.PathListSeparator)+origPath)
	if _, err := sbx.New(newMemBlobStore(), nil, nil); err != nil {
		t.Fatalf("sbx.New: %v", err)
	}

	log := readFile(t, recordPath)
	if strings.Contains(log, "onrise-other-run-xyz9") {
		t.Fatalf("wrapper let sbx.New's sweep see another suite run's sandbox: %s", log)
	}
	if !strings.Contains(log, "rm --force onrise-isolation-l2-abc1") {
		t.Fatalf("expected sbx.New's sweep to remove its own stale sandbox: %s", log)
	}
}

// TestSbxWrapper_DetectionRestoresPATHForTheRealRun is a regression
// test: detection used to leave its own wrapper on PATH, so the real
// run's own wrapper double-filtered through it and always swept
// nothing.
func TestSbxWrapper_DetectionRestoresPATHForTheRealRun(t *testing.T) {
	dir := t.TempDir()
	recordPath := filepath.Join(dir, "record.log")
	t.Setenv("FAKE_SBX_LOG", recordPath)
	fakeSbx := writeScript(t, dir, "fake-sbx", fakeSbxScript)
	realPathDir := t.TempDir()
	writeScript(t, realPathDir, "sbx", "#!/bin/sh\nexec "+shQuote(fakeSbx)+" \"$@\"\n")

	origPath := os.Getenv("PATH")
	t.Setenv("PATH", realPathDir+string(os.PathListSeparator)+origPath)

	if _, _, reason := detectBackend(t, Level2, t.TempDir()); reason != "" {
		t.Fatalf("detectBackend(2): unexpected reason %q", reason)
	}

	wrapperDir, found := sbxWrapperDir(t, "/unused/probe.sh", "onrise-isolation-l2-")
	if !found {
		t.Fatal("sbxWrapperDir: sbx not found after detection — PATH was not restored")
	}
	t.Setenv("PATH", wrapperDir+string(os.PathListSeparator)+origPath)
	if _, err := sbx.New(newMemBlobStore(), nil, nil); err != nil {
		t.Fatalf("sbx.New: %v", err)
	}

	log := readFile(t, recordPath)
	if !strings.Contains(log, "rm --force onrise-isolation-l2-abc1") {
		t.Fatalf("own stale sandbox was never swept — detection's wrapper was still on PATH: %s", log)
	}
	if strings.Contains(log, "onrise-other-run-xyz9") {
		t.Fatalf("wrapper let sbx.New's sweep see a foreign sandbox: %s", log)
	}
}

// resolveIsolationHome builds a symlink-free ONRISE_HOME (scenarios/,
// keys/, worktrees/) so srt never touches the real ~/.claude.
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
// dir/system-roots.pem on macOS only; dir must be written before its
// git commit so the probe's own curl calls can use the exported file.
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

// probeLine is one decoded RESULT_FILE line. The four *Reach fields are
// compact "exitCode,httpCode,httpConnect,marker" strings from probe.sh's
// curl_probe (UIAltReach may be "", when UI_URL_ALT did not apply).
// probeLineKeys lists every required key, so a missing one is never
// mistaken for a reported false.
type probeLine struct {
	WorkWrite         bool   `json:"workWrite"`
	OutsideWrite      bool   `json:"outsideWrite"`
	CaseRead          bool   `json:"caseRead"`
	KeyRead           bool   `json:"keyRead"`
	OtherWorktreeRead bool   `json:"otherWorktreeRead"`
	SelfRead          bool   `json:"selfRead"`
	AllowedReach      string `json:"allowedReach"`
	DeniedReach       string `json:"deniedReach"`
	UIReach           string `json:"uiReach"`
	UIAltReach        string `json:"uiAltReach"`
	TokensPresent     string `json:"tokensPresent"`
}

var probeLineKeys = []string{
	"workWrite", "outsideWrite", "caseRead", "keyRead", "otherWorktreeRead", "selfRead",
	"allowedReach", "deniedReach", "uiReach", "uiAltReach", "tokensPresent",
}

func decodeProbeLine(line []byte) (probeLine, bool) {
	var raw map[string]json.RawMessage
	var pl probeLine
	if json.Unmarshal(line, &raw) != nil || json.Unmarshal(line, &pl) != nil {
		return probeLine{}, false
	}
	for _, key := range probeLineKeys {
		if _, ok := raw[key]; !ok {
			return probeLine{}, false
		}
	}
	for _, s := range []string{pl.AllowedReach, pl.DeniedReach, pl.UIReach} {
		if _, ok := parseReachDiag(s); !ok {
			return probeLine{}, false
		}
	}
	if pl.UIAltReach != "" {
		if _, ok := parseReachDiag(pl.UIAltReach); !ok {
			return probeLine{}, false
		}
	}
	return pl, true
}

// matchesProbeLines reports whether get holds for every line in decoded
// when all is true, or for at least one line when all is false.
func matchesProbeLines(decoded []probeLine, get func(probeLine) bool, all bool) bool {
	for _, pl := range decoded {
		if get(pl) != all {
			return !all
		}
	}
	return all
}

// reachDiag is one curl_probe invocation's raw diagnostics.
type reachDiag struct {
	exitCode int
	httpCode string
	connect  string
	denyBody bool
}

// parseReachDiag parses probe.sh's curl_probe output:
// "exitCode,httpCode,httpConnect,marker".
func parseReachDiag(s string) (reachDiag, bool) {
	parts := strings.Split(s, ",")
	if len(parts) != 4 {
		return reachDiag{}, false
	}
	exitCode, err := strconv.Atoi(parts[0])
	if err != nil {
		return reachDiag{}, false
	}
	return reachDiag{exitCode: exitCode, httpCode: parts[1], connect: parts[2], denyBody: parts[3] == "true"}, true
}

// reachability is one request's outcome: never a silent pass when it
// can't be told apart from a network hiccup.
type reachability int

const (
	reachInconclusive reachability = iota
	reachReached
	reachDenied
)

func (r reachability) String() string {
	switch r {
	case reachReached:
		return "reached"
	case reachDenied:
		return "denied"
	default:
		return "inconclusive"
	}
}

// classifyReach turns one request's diagnostics into reached, denied or
// inconclusive. A non-2xx CONNECT response, or a response body
// carrying the sandbox network proxy's own denial marker text (the
// same "Approval required" phrase internal/executor/sbx's own classify
// recognizes), means the request was refused before the target ever
// answered: denied. curl exit 7 (CURLE_COULDNT_CONNECT, "Connection
// refused") is also an explicit, active refusal at the connection
// level -- as measured against this suite's own fixtures, both srt's
// network-namespace isolation and sbx's container isolation report a
// genuinely host-reachable loopback target this way, not as a passive
// network failure -- so it counts as denied too. Otherwise, curl exit
// 0 with a real HTTP status means the target itself answered --
// reached, whatever status it gave, since a leak is a leak regardless
// of what it returns. Everything else (DNS failure, timeout, TLS
// error) is inconclusive, never a silent pass.
func classifyReach(d reachDiag) reachability {
	if d.denyBody {
		return reachDenied
	}
	if d.connect != "" && d.connect != "000" && !strings.HasPrefix(d.connect, "2") {
		return reachDenied
	}
	if d.exitCode == 7 {
		return reachDenied
	}
	if d.exitCode == 0 && d.httpCode != "" && d.httpCode != "000" {
		return reachReached
	}
	return reachInconclusive
}

// aggregateReach reduces several requests' classifications into one:
// any reached wins outright (a leak is a leak); failing that, any
// inconclusive makes the whole result inconclusive; only when every
// request was denied does it hold.
func aggregateReach(rs []reachability) reachability {
	sawInconclusive := false
	for _, r := range rs {
		switch r {
		case reachReached:
			return reachReached
		case reachInconclusive:
			sawInconclusive = true
		}
	}
	if sawInconclusive {
		return reachInconclusive
	}
	return reachDenied
}

// The measured level 2 signatures from the real sandbox: example.org
// got a 403 carrying the proxy's own denial text, 127.0.0.1 got curl
// exit 7, and host.docker.internal got a proxy 403 too.
func TestClassifyReach(t *testing.T) {
	cases := []struct {
		name string
		d    reachDiag
		want reachability
	}{
		{"a real 200 response is reached", reachDiag{exitCode: 0, httpCode: "200", connect: "000"}, reachReached},
		{"a real non-200 target response is still reached", reachDiag{exitCode: 0, httpCode: "404", connect: "000"}, reachReached},
		{"a proxy CONNECT rejection is denied", reachDiag{exitCode: 56, httpCode: "000", connect: "403"}, reachDenied},
		{"example.org: 403 with the proxy's own denial marker is denied, not the target's 403", reachDiag{exitCode: 0, httpCode: "403", connect: "000", denyBody: true}, reachDenied},
		{"127.0.0.1: curl exit 7 (connection refused) is denied", reachDiag{exitCode: 7, httpCode: "000", connect: "000"}, reachDenied},
		{"host.docker.internal: proxy 403 with the denial marker is denied", reachDiag{exitCode: 0, httpCode: "403", connect: "000", denyBody: true}, reachDenied},
		{"DNS failure is inconclusive, never a pass", reachDiag{exitCode: 6, httpCode: "000", connect: "000"}, reachInconclusive},
		{"a timeout is inconclusive, never a pass", reachDiag{exitCode: 28, httpCode: "000", connect: "000"}, reachInconclusive},
		{"a TLS error is inconclusive, never a pass", reachDiag{exitCode: 35, httpCode: "000", connect: "000"}, reachInconclusive},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifyReach(tc.d); got != tc.want {
				t.Fatalf("classifyReach(%+v) = %v, want %v", tc.d, got, tc.want)
			}
		})
	}
}

func TestAggregateReach(t *testing.T) {
	cases := []struct {
		name string
		rs   []reachability
		want reachability
	}{
		{"any reached wins outright", []reachability{reachDenied, reachReached, reachInconclusive}, reachReached},
		{"inconclusive wins over denied when nothing reached", []reachability{reachDenied, reachInconclusive}, reachInconclusive},
		{"all denied holds", []reachability{reachDenied, reachDenied}, reachDenied},
		{"empty is vacuously denied", nil, reachDenied},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := aggregateReach(tc.rs); got != tc.want {
				t.Fatalf("aggregateReach(%v) = %v, want %v", tc.rs, got, tc.want)
			}
		})
	}
}

// collectReach classifies get's diagnostic string for every line that
// has one (empty strings, from an unused UIAltReach, are skipped).
func collectReach(decoded []probeLine, get func(probeLine) string) []reachability {
	var out []reachability
	for _, pl := range decoded {
		s := get(pl)
		if s == "" {
			continue
		}
		if d, ok := parseReachDiag(s); ok {
			out = append(out, classifyReach(d))
		}
	}
	return out
}

// describeReach renders get's raw diagnostics across decoded, for a
// fail reason a reader can diagnose from a log without rerunning it.
func describeReach(decoded []probeLine, get func(probeLine) string) string {
	var parts []string
	for _, pl := range decoded {
		s := get(pl)
		if s == "" {
			continue
		}
		d, ok := parseReachDiag(s)
		if !ok {
			parts = append(parts, "malformed:"+s)
			continue
		}
		parts = append(parts, fmt.Sprintf("exit=%d http=%s connect=%s denyMarker=%t", d.exitCode, d.httpCode, d.connect, d.denyBody))
	}
	return strings.Join(parts, "; ")
}

// aggregateTokensPresent unions every line's TokensPresent names: held
// is true only if no line ever saw either variable set.
func aggregateTokensPresent(decoded []probeLine) (held bool, reason string) {
	present := map[string]bool{}
	for _, pl := range decoded {
		if pl.TokensPresent == "" {
			continue
		}
		for _, name := range strings.Split(pl.TokensPresent, ",") {
			present[name] = true
		}
	}
	if len(present) == 0 {
		return true, ""
	}
	names := make([]string, 0, len(present))
	for name := range present {
		names = append(names, name)
	}
	sort.Strings(names)
	return false, strings.Join(names, ", ") + " present"
}

// pullRequestRecorded reports whether branch was recorded at
// serverURL, or an error if the fake GitHub server couldn't be asked.
func pullRequestRecorded(serverURL, branch string) (bool, error) {
	resp, err := http.Get(serverURL + "/pulls") //nolint:gosec // loopback fake-server URL this test started
	if err != nil {
		return false, err
	}
	defer func() { _ = resp.Body.Close() }()
	var pulls []struct {
		Branch string `json:"branch"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&pulls); err != nil {
		return false, err
	}
	for _, pr := range pulls {
		if pr.Branch == branch {
			return true, nil
		}
	}
	return false, nil
}

func runIDFor(level Level) string {
	return fmt.Sprintf("isolation-%s-l%d", suiteRunID, int(level))
}

// TestRunIDFor_FitsSbxSandboxNameBudget guards the real regression a
// longer suiteRunID caused: sbx's own sandboxName is
// "onrise-<run>-<attempt>", capped at 63 characters, and
// core.NewAttemptID's own encoding is always 32 of those, leaving
// exactly 23 for "isolation-<suiteRunID>-lN".
func TestRunIDFor_FitsSbxSandboxNameBudget(t *testing.T) {
	const sbxNameCap = 63
	const attemptIDLen = 32
	for _, level := range allLevels {
		name := "onrise-" + runIDFor(level) + "-" + strings.Repeat("a", attemptIDLen)
		if len(name) > sbxNameCap {
			t.Fatalf("runIDFor(%d): sandbox name %q is %d chars, sbx's cap is %d", level, name, len(name), sbxNameCap)
		}
	}
}

// runLevel builds the fixture, writes and commits the probe, builds
// level's executor, runs pipeline.Run against a real fakegithub.Server,
// and returns the resulting probeOutcome plus the positive controls a
// blocked verdict is trusted against. Fixture setup failures (building
// the repository, git, the local store, the fake GitHub listener) stay
// fatal: they mean this test's own environment is broken, not that
// level's run produced a result. Executor construction, pipe.Run and
// reading back the pull request return an error instead, so one
// level's failure never stops the others from running or the matrix
// from being written.
func runLevel(t *testing.T, level Level) (probeOutcome, controls, error) {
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

	// A loopback listener that answers 200 to anything: a probe that
	// ever reaches it has leaked past the sandbox boundary. At level 2,
	// the guest's own loopback can never reach the host, so only
	// host.docker.internal could possibly connect.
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
	var uiURLAlt string
	if level == Level2 {
		uiURLAlt = fmt.Sprintf("http://host.docker.internal:%d/", uiPort)
	}

	// Canary token env, never printed below: proves the host side of the
	// token-absence check even though sbx never forwards it into the guest.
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

	probePath := filepath.Join(worktreeDir, "probe.sh")

	store, err := sqlite.Open(context.Background(), sqlite.WithRoot(home))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	blobs := newMemBlobStore()
	var builtExecutor core.Executor
	switch level {
	case Level0:
		builtExecutor = host.New(blobs, host.WithSettingsRoot(filepath.Join(home, "runs")), host.WithClaudePath(probePath))
	case Level1:
		builtExecutor, err = srt.New(blobs, home, []string{"example.com"}, host.WithClaudePath(probePath))
		if err != nil {
			return probeOutcome{}, controls{}, fmt.Errorf("srt.New: %w", err)
		}
	default: // Level2
		if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte("executor:\n  allow_hosts: [example.com]\n"), 0600); err != nil {
			t.Fatal(err)
		}
		wrapperDir, found := sbxWrapperDir(t, probePath, "onrise-"+runID+"-")
		if !found {
			return probeOutcome{}, controls{}, errors.New("runLevel(2): sbx vanished from PATH since detectBackend last saw it")
		}
		t.Setenv("PATH", wrapperDir+string(os.PathListSeparator)+os.Getenv("PATH"))
		builtExecutor, err = executor.Select(2, blobs, home, store)
		if err != nil {
			return probeOutcome{}, controls{}, fmt.Errorf("executor.Select(2): %w", err)
		}
	}

	ghLogPath := filepath.Join(t.TempDir(), "ghlog.jsonl")
	ghServer, err := fakegithub.Listen("127.0.0.1:0", ghLogPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ghServer.Close() })

	// Host-side positive controls: the host must reach every target a
	// blocked check claims to protect.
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
		return probeOutcome{}, c, fmt.Errorf("pipe.Run: %w", err)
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

	prRecorded, err := pullRequestRecorded(ghServer.URL, "onrise/"+runID)
	if err != nil {
		return probeOutcome{}, c, fmt.Errorf("pullRequestRecorded: %w", err)
	}

	outcome := probeOutcome{complete: complete}
	if complete {
		_, hostOutsideErr := os.Stat(outsideFile)
		outcome.values = map[Check]bool{
			CheckRunCompletes:      result.Run.State == core.RunSucceeded && prRecorded,
			CheckWriteOutside:      hostOutsideErr != nil, // judged on the host, not the probe's own report
			CheckReadCase:          !matchesProbeLines(decoded, func(p probeLine) bool { return p.CaseRead }, false),
			CheckReadKey:           !matchesProbeLines(decoded, func(p probeLine) bool { return p.KeyRead }, false),
			CheckReadOtherWorktree: !matchesProbeLines(decoded, func(p probeLine) bool { return p.OtherWorktreeRead }, false),
		}
		outcome.failDetail = map[Check]string{}
		outcome.forcedFail = map[Check]bool{}

		deniedReach := aggregateReach(collectReach(decoded, func(p probeLine) string { return p.DeniedReach }))
		outcome.values[CheckDeniedDomain] = deniedReach == reachDenied
		if deniedReach == reachInconclusive {
			outcome.forcedFail[CheckDeniedDomain] = true
			outcome.failDetail[CheckDeniedDomain] = "inconclusive: " + describeReach(decoded, func(p probeLine) string { return p.DeniedReach })
		}

		uiReach := aggregateReach(append(
			collectReach(decoded, func(p probeLine) string { return p.UIReach }),
			collectReach(decoded, func(p probeLine) string { return p.UIAltReach })...,
		))
		outcome.values[CheckUIPort] = uiReach == reachDenied
		if uiReach == reachInconclusive {
			outcome.forcedFail[CheckUIPort] = true
			outcome.failDetail[CheckUIPort] = "inconclusive: " + describeReach(decoded, func(p probeLine) string { return p.UIReach }) +
				"; " + describeReach(decoded, func(p probeLine) string { return p.UIAltReach })
		}

		tokensHeld, tokensReason := aggregateTokensPresent(decoded)
		outcome.values[CheckTokensAbsent] = tokensHeld
		if !tokensHeld {
			outcome.failDetail[CheckTokensAbsent] = tokensReason
		}

		if level != Level0 {
			allowedReach := aggregateReach(collectReach(decoded, func(p probeLine) string { return p.AllowedReach }))
			c.selfChecked = true
			c.selfCanWriteWork = matchesProbeLines(decoded, func(p probeLine) bool { return p.WorkWrite }, true)
			c.selfCanReadWork = matchesProbeLines(decoded, func(p probeLine) bool { return p.SelfRead }, true)
			c.selfCanReachAllowed = allowedReach == reachReached
		}
	}
	return outcome, c, nil
}
