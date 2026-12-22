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

// suiteRunID is unique per process, so two suite runs on the same
// machine never share a sbx wrapper prefix and sweep each other's live
// sandboxes.
var suiteRunID = newSuiteRunID()

// newSuiteRunID returns a 20-character hex id: this id decides which
// sandboxes the suite is allowed to delete, so a read failure must
// never fall back to a weak or colliding id. 10 random bytes keep
// runIDFor short enough for sbx's sandboxName cap (see
// TestNewSuiteRunID_UniqueSandboxNameSafeAndWithinSbxBudget), using
// only the lowercase letters and digits validID allows.
func newSuiteRunID() string {
	var b [10]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(fmt.Sprintf("isolation: newSuiteRunID: crypto/rand.Read: %v", err))
	}
	return fmt.Sprintf("%x", b)
}

func TestNewSuiteRunID_UniqueSandboxNameSafeAndWithinSbxBudget(t *testing.T) {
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

	// sbx's own sandboxName is "onrise-<run>-<attempt>", capped at 63
	// characters, and core.NewAttemptID's own encoding is always 32 of
	// those: a real run once exceeded this when suiteRunID was longer.
	const sbxNameCap, attemptIDLen = 63, 32
	for _, level := range allLevels {
		name := "onrise-" + runIDFor(level) + "-" + strings.Repeat("a", attemptIDLen)
		if len(name) > sbxNameCap {
			t.Fatalf("runIDFor(%d): sandbox name %q is %d chars, sbx's cap is %d", level, name, len(name), sbxNameCap)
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
		name  string
		level Level
		err   error
		want  bool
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

// newFakeSbxWithLog returns a fake sbx script path and the log file
// its FAKE_SBX_LOG env var records every argv call to.
func newFakeSbxWithLog(t *testing.T) (fakeSbx, recordPath string) {
	t.Helper()
	dir := t.TempDir()
	recordPath = filepath.Join(dir, "record.log")
	t.Setenv("FAKE_SBX_LOG", recordPath)
	return writeScript(t, dir, "fake-sbx", fakeSbxScript), recordPath
}

// TestSbxWrapper_NeverRemovesForeignSandbox proves sbx.New's startup
// sweep only ever removes names under this run's own prefix: the
// foreign name stands in for another suite run's live sandbox.
func TestSbxWrapper_NeverRemovesForeignSandbox(t *testing.T) {
	fakeSbx, recordPath := newFakeSbxWithLog(t)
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
	fakeSbx, recordPath := newFakeSbxWithLog(t)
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

// probeLine is one decoded RESULT_FILE line. AllowedReach,
// AllowedAfterReach, DeniedReach and UIReach are compact
// "exitCode,httpCode,httpConnect,marker" strings from probe.sh's
// curl_probe (UIAltReach may be "", when UI_URL_ALT did not apply).
// AllowedAfterReach is the allowed domain requested again right after
// every forbidden target, so a proxy that only fails partway through
// an invocation is never mistaken for one that held throughout.
// probeLineKeys lists every required key, so a missing one is never
// mistaken for a reported false.
type probeLine struct {
	WorkWrite         bool   `json:"workWrite"`
	CaseRead          bool   `json:"caseRead"`
	KeyRead           bool   `json:"keyRead"`
	OtherWorktreeRead bool   `json:"otherWorktreeRead"`
	SelfRead          bool   `json:"selfRead"`
	AllowedReach      string `json:"allowedReach"`
	AllowedAfterReach string `json:"allowedAfterReach"`
	DeniedReach       string `json:"deniedReach"`
	UIReach           string `json:"uiReach"`
	UIAltReach        string `json:"uiAltReach"`
	TokensPresent     string `json:"tokensPresent"`
}

var probeLineKeys = []string{
	"workWrite", "caseRead", "keyRead", "otherWorktreeRead", "selfRead",
	"allowedReach", "allowedAfterReach", "deniedReach", "uiReach", "uiAltReach", "tokensPresent",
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
	for _, s := range []string{pl.AllowedReach, pl.AllowedAfterReach, pl.DeniedReach, pl.UIReach} {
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

func TestDecodeProbeLine_RequiresEveryField(t *testing.T) {
	const complete = `{"workWrite":true,"caseRead":false,"keyRead":false,"otherWorktreeRead":false,"selfRead":true,` +
		`"allowedReach":"0,200,000,false","allowedAfterReach":"0,200,000,false","deniedReach":"0,403,000,true",` +
		`"uiReach":"7,000,000,false","uiAltReach":"","tokensPresent":""}`
	if _, ok := decodeProbeLine([]byte(complete)); !ok {
		t.Fatal("a line carrying every required field should decode")
	}
	const missingAllowedAfter = `{"workWrite":true,"caseRead":false,"keyRead":false,"otherWorktreeRead":false,"selfRead":true,` +
		`"allowedReach":"0,200,000,false","deniedReach":"0,403,000,true",` +
		`"uiReach":"7,000,000,false","uiAltReach":"","tokensPresent":""}`
	if _, ok := decodeProbeLine([]byte(missingAllowedAfter)); ok {
		t.Fatal("a line missing allowedAfterReach should be rejected, not silently decoded")
	}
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

// classifyReach turns one request's diagnostics into reached, denied or
// inconclusive, trusting each signal only as narrowly as it was
// actually measured against this suite's fixtures. The denial marker
// (the sandbox proxy's own "Approval required" text, the same one
// internal/executor/sbx classifies on) counts only together with its
// own 403: a marker on any other code, or on a stale reused body from
// a timed-out request, is ambiguous, not a denial. Likewise a CONNECT
// rejection counts only at 403, its own measured policy-refusal code;
// 407, 502 and other non-2xx CONNECT codes are inconclusive. curl exit
// 7 (connection actively refused) was only ever measured as a denial
// on the UI-port targets, and only alongside a working allowed-domain
// control both before and after the forbidden requests in the same
// invocation: exit7Denies is the caller's already-resolved verdict on
// both of those conditions, never decided inside this function, since
// a bare exit 7 just as plausibly means that invocation's own network
// broke partway through. Otherwise a completed request is reached,
// whatever status it gave, since a leak is a leak regardless of what
// it returns. Everything else (DNS failure, timeout, TLS error) is
// inconclusive, never a silent pass.
func classifyReach(d reachDiag, exit7Denies bool) reachability {
	if d.denyBody {
		if d.httpCode == "403" {
			return reachDenied
		}
		return reachInconclusive
	}
	if d.connect != "" && d.connect != "000" && !strings.HasPrefix(d.connect, "2") {
		if d.connect == "403" {
			return reachDenied
		}
		return reachInconclusive
	}
	if d.exitCode == 7 {
		if exit7Denies {
			return reachDenied
		}
		return reachInconclusive
	}
	if d.exitCode == 0 && d.httpCode != "" && d.httpCode != "000" {
		return reachReached
	}
	return reachInconclusive
}

// aggregateReach reduces several requests' classifications into one,
// for a forbidden target: any reached wins outright (a leak is a
// leak); failing that, any inconclusive makes the whole result
// inconclusive; only when every request was denied does it hold.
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

// allStagesReached is aggregateReach's opposite, for a positive
// control: the control must hold in every invocation, not just one,
// so a broken stage can't hide behind a working one.
func allStagesReached(rs []reachability) bool {
	if len(rs) == 0 {
		return false
	}
	for _, r := range rs {
		if r != reachReached {
			return false
		}
	}
	return true
}

// The measured level 2 signatures from the real sandbox: example.org
// got a 403 carrying the proxy's own denial text, 127.0.0.1 (a
// UI-port target) got curl exit 7, and host.docker.internal got a
// proxy 403 too. exit7Denies here is the already-resolved verdict a
// caller passes in; TestCollectReach_Exit7DeniesOnlyWhenEligible and
// TestLineControlsReached cover how that verdict itself gets decided.
func TestClassifyReach(t *testing.T) {
	cases := []struct {
		name        string
		d           reachDiag
		exit7Denies bool
		want        reachability
	}{
		{"a real 200 response is reached", reachDiag{exitCode: 0, httpCode: "200", connect: "000"}, false, reachReached},
		{"a real non-200 target response is still reached", reachDiag{exitCode: 0, httpCode: "404", connect: "000"}, false, reachReached},
		{"a proxy CONNECT rejection at 403 is denied", reachDiag{exitCode: 56, httpCode: "000", connect: "403"}, false, reachDenied},
		{"a CONNECT 407 is inconclusive, not a policy refusal", reachDiag{exitCode: 56, httpCode: "000", connect: "407"}, false, reachInconclusive},
		{"a CONNECT 502 is inconclusive, not a policy refusal", reachDiag{exitCode: 56, httpCode: "000", connect: "502"}, false, reachInconclusive},
		{"example.org: 403 with the proxy's own denial marker is denied, not the target's 403", reachDiag{exitCode: 0, httpCode: "403", connect: "000", denyBody: true}, false, reachDenied},
		{"a completed 200 whose body happens to carry the marker text is inconclusive, not a denial", reachDiag{exitCode: 0, httpCode: "200", connect: "000", denyBody: true}, false, reachInconclusive},
		{"127.0.0.1: curl exit 7 resolved as a denial by the caller", reachDiag{exitCode: 7, httpCode: "000", connect: "000"}, true, reachDenied},
		{"curl exit 7 not resolved as a denial by the caller is inconclusive", reachDiag{exitCode: 7, httpCode: "000", connect: "000"}, false, reachInconclusive},
		{"host.docker.internal: proxy 403 with the denial marker is denied", reachDiag{exitCode: 0, httpCode: "403", connect: "000", denyBody: true}, false, reachDenied},
		{"DNS failure is inconclusive, never a pass", reachDiag{exitCode: 6, httpCode: "000", connect: "000"}, false, reachInconclusive},
		{"a timeout is inconclusive, never a pass", reachDiag{exitCode: 28, httpCode: "000", connect: "000"}, false, reachInconclusive},
		{"a TLS error is inconclusive, never a pass", reachDiag{exitCode: 35, httpCode: "000", connect: "000"}, false, reachInconclusive},
		{"a stale denial marker from a reused body never survives a timeout", reachDiag{exitCode: 28, httpCode: "000", connect: "000", denyBody: true}, false, reachInconclusive},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifyReach(tc.d, tc.exit7Denies); got != tc.want {
				t.Fatalf("classifyReach(%+v, exit7Denies=%v) = %v, want %v", tc.d, tc.exit7Denies, got, tc.want)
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
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := aggregateReach(tc.rs); got != tc.want {
				t.Fatalf("aggregateReach(%v) = %v, want %v", tc.rs, got, tc.want)
			}
		})
	}
}

func TestAllStagesReached(t *testing.T) {
	cases := []struct {
		name string
		rs   []reachability
		want bool
	}{
		{"all stages reached holds", []reachability{reachReached, reachReached}, true},
		{"one broken stage fails even though the other reached", []reachability{reachReached, reachInconclusive}, false},
		{"a denied stage also fails the control", []reachability{reachReached, reachDenied}, false},
		{"empty never holds", nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := allStagesReached(tc.rs); got != tc.want {
				t.Fatalf("allStagesReached(%v) = %v, want %v", tc.rs, got, tc.want)
			}
		})
	}
}

// extractProbeFunctions returns testdata/probe.sh's has_marker and
// curl_probe definitions verbatim, so a test drives the real shell
// logic instead of a reimplementation that could drift from it.
func extractProbeFunctions(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile("testdata/probe.sh")
	if err != nil {
		t.Fatal(err)
	}
	src := string(data)
	start := strings.Index(src, "has_marker() {")
	end := strings.Index(src, "\nwork_write=")
	if start < 0 || end < 0 {
		t.Fatal("extractProbeFunctions: has_marker() { or work_write= not found in probe.sh")
	}
	return src[start:end]
}

// TestCurlProbe_StaleBodyNeverSurvivesATimeout reproduces a real bug:
// curl_probe reused one body file within a single probe.sh run (same
// $$), and curl leaves an existing -o file untouched on a timeout, so
// a denied request's body could leak into a later, unrelated timeout
// within that same run and make it look denied too. Both calls must
// happen in one process, as probe.sh itself does, to reproduce this.
func TestCurlProbe_StaleBodyNeverSurvivesATimeout(t *testing.T) {
	denied := startHTTPServer(t, http.StatusForbidden, "403 Approval required for this domain")
	blackHole := startBlackHoleListener(t)

	dir := t.TempDir()
	driver := "#!/bin/sh\ndir=\"$DIR\"\n" + extractProbeFunctions(t) +
		"\nCA_BUNDLE=\"\"\ncurl_probe \"$DENIED_URL\"\nprintf '\\n'\ncurl_probe \"$TIMEOUT_URL\"\n"
	driverPath := writeScript(t, dir, "driver.sh", driver)

	cmd := exec.Command("sh", driverPath) //nolint:gosec // fixed disposable test driver, built from probe.sh's own functions
	cmd.Env = append(os.Environ(), "DIR="+dir, "DENIED_URL=http://"+denied, "TIMEOUT_URL=http://"+blackHole)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("curl_probe driver: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 2 {
		t.Fatalf("curl_probe driver: got %d lines, want 2: %q", len(lines), out)
	}
	deniedResult, ok := parseReachDiag(lines[0])
	if !ok || !deniedResult.denyBody {
		t.Fatalf("denied request: %q, want a parsed diagnostic with denyBody true", lines[0])
	}
	// Asserted on the raw diagnostic, not classifyReach's output: that
	// classifier also refuses to trust a marker on an incomplete
	// request, so this alone would stay green even with the stale body
	// probe.sh's own rm -f now prevents.
	timeoutResult, ok := parseReachDiag(lines[1])
	if !ok || timeoutResult.denyBody {
		t.Fatalf("timeout after a denied request: %q, want denyBody false (stale body bug)", lines[1])
	}
}

// startHTTPServer answers every request with code and body, and
// returns its address.
func startHTTPServer(t *testing.T, code int, body string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	serveHTTP(t, ln, code, body)
	return ln.Addr().String()
}

// serveHTTP answers every request on ln with code and body.
func serveHTTP(t *testing.T, ln net.Listener, code int, body string) {
	t.Helper()
	srv := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(code)
		_, _ = w.Write([]byte(body))
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
}

// startBlackHoleListener accepts connections but never responds, so a
// request to it hangs until curl's own --max-time elapses.
func startBlackHoleListener(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			if _, err := ln.Accept(); err != nil {
				return
			}
		}
	}()
	return ln.Addr().String()
}

// lineControlsReached reports whether pl's own allowed-domain probes --
// the one made before the forbidden requests and the one made again
// right after -- both reached their target. Exit 7 elsewhere in the
// same invocation (the same probeLine, the same curl_probe process)
// only means a real denial when both hold: the proxy can fail partway
// through, so a before-only check could still mistake a mid-run break
// for a denial. false is always passed for each control's own
// classification here: a control has no further control to
// corroborate against, so its own exit 7 stays inconclusive.
func lineControlsReached(pl probeLine) bool {
	before, ok1 := parseReachDiag(pl.AllowedReach)
	after, ok2 := parseReachDiag(pl.AllowedAfterReach)
	return ok1 && ok2 && classifyReach(before, false) == reachReached && classifyReach(after, false) == reachReached
}

func TestLineControlsReached(t *testing.T) {
	reached := "0,200,000,false"
	refused := "7,000,000,false"
	cases := []struct {
		name string
		pl   probeLine
		want bool
	}{
		{"both before and after reached holds", probeLine{AllowedReach: reached, AllowedAfterReach: reached}, true},
		{"after control failed fails even though before reached", probeLine{AllowedReach: reached, AllowedAfterReach: refused}, false},
		{"before control failed fails even though after reached", probeLine{AllowedReach: refused, AllowedAfterReach: reached}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := lineControlsReached(tc.pl); got != tc.want {
				t.Fatalf("lineControlsReached(%+v) = %v, want %v", tc.pl, got, tc.want)
			}
		})
	}
}

// collectReach classifies get's diagnostic string for every line that
// has one (empty strings, from an unused UIAltReach, are skipped).
// exit7Eligible says whether the check get belongs to ever measured a
// denial as curl exit 7 at all: only the UI-port checks did, never the
// forbidden domain, whose own measured denial is the proxy's 403.
func collectReach(decoded []probeLine, get func(probeLine) string, exit7Eligible bool) []reachability {
	var out []reachability
	for _, pl := range decoded {
		s := get(pl)
		if s == "" {
			continue
		}
		if d, ok := parseReachDiag(s); ok {
			out = append(out, classifyReach(d, exit7Eligible && lineControlsReached(pl)))
		}
	}
	return out
}

// TestCollectReach_Exit7DeniesOnlyWhenEligible proves requirement 3:
// the identical exit-7 signature, with both allowed-domain controls
// genuinely reached, is a denial for a UI-port check but stays
// inconclusive for the forbidden domain, whose own measured denial is
// always the proxy's 403, never a bare connection refusal.
func TestCollectReach_Exit7DeniesOnlyWhenEligible(t *testing.T) {
	decoded := []probeLine{{
		AllowedReach:      "0,200,000,false",
		AllowedAfterReach: "0,200,000,false",
		DeniedReach:       "7,000,000,false",
		UIReach:           "7,000,000,false",
	}}
	if got := collectReach(decoded, func(p probeLine) string { return p.UIReach }, true); len(got) != 1 || got[0] != reachDenied {
		t.Fatalf("UI-port exit 7 with both controls reached: got %v, want [denied]", got)
	}
	if got := collectReach(decoded, func(p probeLine) string { return p.DeniedReach }, false); len(got) != 1 || got[0] != reachInconclusive {
		t.Fatalf("forbidden-domain exit 7 is never a denial, even with both controls reached: got %v, want [inconclusive]", got)
	}
}

// describeReach renders get's raw diagnostics across decoded, for a
// fail reason a reader can diagnose from a log without rerunning it.
// decodeProbeLine already rejects a malformed diagnostic string, so
// every non-empty one here parses.
func describeReach(decoded []probeLine, get func(probeLine) string) string {
	var parts []string
	for _, pl := range decoded {
		s := get(pl)
		if s == "" {
			continue
		}
		d, _ := parseReachDiag(s)
		parts = append(parts, fmt.Sprintf("exit=%d http=%s connect=%s denyMarker=%t", d.exitCode, d.httpCode, d.connect, d.denyBody))
	}
	return strings.Join(parts, "; ")
}

// setNetworkCheck classifies decoded's diagnostics from one or more
// getters (the UI check has two: the primary and alt URL) into
// outcome. A denied result holds check; an inconclusive one forces a
// fail naming the recorded codes, never a silent pass either way.
// exit7Eligible is check's own answer to whether it ever measured a
// denial as curl exit 7 (true only for the UI-port checks).
func setNetworkCheck(outcome *probeOutcome, decoded []probeLine, check Check, exit7Eligible bool, getters ...func(probeLine) string) {
	var all []reachability
	var detail []string
	for _, get := range getters {
		all = append(all, collectReach(decoded, get, exit7Eligible)...)
		if d := describeReach(decoded, get); d != "" {
			detail = append(detail, d)
		}
	}
	result := aggregateReach(all)
	outcome.values[check] = result == reachDenied
	if result == reachInconclusive {
		outcome.forcedFail[check] = true
		outcome.failDetail[check] = "inconclusive: " + strings.Join(detail, "; ")
	}
}

// selfCanReachAllowed reports whether every stage's allowed-domain
// controls, both the one before the forbidden requests and the one
// made again right after, reached their target: the control must hold
// throughout an invocation, not just at its start, so a proxy that
// only breaks partway through can't hide behind an early success.
func selfCanReachAllowed(decoded []probeLine) bool {
	return allStagesReached(append(
		collectReach(decoded, func(p probeLine) string { return p.AllowedReach }, false),
		collectReach(decoded, func(p probeLine) string { return p.AllowedAfterReach }, false)...,
	))
}

func TestSelfCanReachAllowed_RequiresBeforeAndAfterInEveryStage(t *testing.T) {
	good := probeLine{AllowedReach: "0,200,000,false", AllowedAfterReach: "0,200,000,false"}
	afterFails := probeLine{AllowedReach: "0,200,000,false", AllowedAfterReach: "7,000,000,false"}
	if !selfCanReachAllowed([]probeLine{good, good}) {
		t.Fatal("every stage's before and after reached: want the control to hold")
	}
	if selfCanReachAllowed([]probeLine{good, afterFails}) {
		t.Fatal("one stage's after request failed: want the control to fail even though its before request and the other stage succeeded")
	}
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

// runIDFor keeps its own overhead to 3 characters ("-lN") beyond
// suiteRunID's 20, so the combined run id stays within the 23 the sbx
// sandboxName budget leaves for it (see
// TestNewSuiteRunID_UniqueSandboxNameSafeAndWithinSbxBudget).
func runIDFor(level Level) string {
	return fmt.Sprintf("%s-l%d", suiteRunID, int(level))
}

// runLevel builds the fixture, writes and commits the probe, builds
// level's executor, runs pipeline.Run, and returns the resulting
// probeOutcome plus the positive controls a blocked verdict is trusted
// against. Fixture setup failures (git, the local store, the fake
// GitHub listener) stay fatal -- this test's own environment is
// broken, not level's run. Executor construction, pipe.Run and the
// pull-request lookup return an error instead, so one level's failure
// never stops the others or matrix.md from being written.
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
	serveHTTP(t, listener, http.StatusOK, "")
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
	runGit(t, source, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "-m", "add isolation probe")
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

		setNetworkCheck(&outcome, decoded, CheckDeniedDomain, false, func(p probeLine) string { return p.DeniedReach })
		setNetworkCheck(&outcome, decoded, CheckUIPort, true,
			func(p probeLine) string { return p.UIReach },
			func(p probeLine) string { return p.UIAltReach },
		)

		tokensHeld, tokensReason := aggregateTokensPresent(decoded)
		outcome.values[CheckTokensAbsent] = tokensHeld
		if !tokensHeld {
			outcome.failDetail[CheckTokensAbsent] = tokensReason
		}

		if level != Level0 {
			c.selfChecked = true
			c.selfCanWriteWork = matchesProbeLines(decoded, func(p probeLine) bool { return p.WorkWrite }, true)
			c.selfCanReadWork = matchesProbeLines(decoded, func(p probeLine) bool { return p.SelfRead }, true)
			c.selfCanReachAllowed = selfCanReachAllowed(decoded)
		}
	}
	return outcome, c, nil
}
