package sbx

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/store/sqlite"
)

// requireRealSbx skips with a reason unless a working real sbx is on PATH.
// It never creates, removes or otherwise touches a sandbox: the trivial
// "ls -q" check is read-only.
func requireRealSbx(t *testing.T) string {
	t.Helper()
	if testing.Short() {
		t.Skip("real sbx test skipped in short mode: it creates and removes real sandboxes and a throwaway ssh-agent")
	}
	path, err := exec.LookPath("sbx")
	if err != nil {
		t.Skip("real sbx missing: sbx")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "ls", "-q") //nolint:gosec // resolved sbx binary
	if _, err := cmd.Output(); err != nil {
		t.Skipf("real sbx ls -q failed: %v", err)
	}
	return path
}

func randomHex(t *testing.T, n int) string {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

// throwawayAgent starts a dedicated ssh-agent bound, with -a, to a socket
// in a short directory from os.MkdirTemp rather than under t.TempDir():
// t.TempDir() nests the test name into the path, which can exceed the
// roughly 104-byte UNIX socket path limit on macOS. It generates a
// throwaway ed25519 key, loads it into that agent only, and registers
// cleanup of the agent, the key and the socket directory. It never touches
// the real user's own SSH_AUTH_SOCK or keys.
func throwawayAgent(t *testing.T) (sock, pubKey string) {
	t.Helper()
	agentPath, err := exec.LookPath("ssh-agent")
	if err != nil {
		t.Skip("real sbx test needs ssh-agent: missing")
	}
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Skip("real sbx test needs ssh-keygen: missing")
	}
	if _, err := exec.LookPath("ssh-add"); err != nil {
		t.Skip("real sbx test needs ssh-add: missing")
	}
	sockDir, err := os.MkdirTemp("", "sbxssh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sock = filepath.Join(sockDir, "a")
	out, err := exec.Command(agentPath, "-a", sock, "-s").Output() //nolint:gosec // fixed binary, test-chosen socket path
	if err != nil {
		t.Fatalf("start throwaway ssh-agent: %v", err)
	}
	pidMatch := regexp.MustCompile(`SSH_AGENT_PID=(\d+);`).FindSubmatch(out)
	if pidMatch == nil {
		t.Fatalf("parse throwaway ssh-agent output: %q", out)
	}
	pid := string(pidMatch[1])
	t.Cleanup(func() {
		killCmd := exec.Command(agentPath, "-k") //nolint:gosec // fixed binary, no untrusted args
		killCmd.Env = append(os.Environ(), "SSH_AUTH_SOCK="+sock, "SSH_AGENT_PID="+pid)
		_ = killCmd.Run()
	})

	dir := t.TempDir()
	keyPath := filepath.Join(dir, "id_ed25519")
	if out, err := exec.Command("ssh-keygen", "-t", "ed25519", "-N", "", "-f", keyPath, "-C", "realsbxtest").CombinedOutput(); err != nil { //nolint:gosec // fixed args, test-owned temp path
		t.Fatalf("generate throwaway key: %v: %s", err, out)
	}
	addCmd := exec.Command("ssh-add", keyPath) //nolint:gosec // fixed binary, test-owned temp path
	addCmd.Env = append(os.Environ(), "SSH_AUTH_SOCK="+sock)
	if out, err := addCmd.CombinedOutput(); err != nil {
		t.Fatalf("ssh-add throwaway key: %v: %s", err, out)
	}
	pubBytes, err := os.ReadFile(keyPath + ".pub") //nolint:gosec // test-owned temp path
	if err != nil {
		t.Fatal(err)
	}
	return sock, strings.TrimSpace(string(pubBytes))
}

// buildRealAgentWrapper builds the fail-closed PATH-shadowing wrapper and
// returns the directory holding it.
func buildRealAgentWrapper(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "sbx")
	out, err := exec.Command("go", "build", "-o", bin, "./testdata/realagentwrapper").CombinedOutput() //nolint:gosec // fixed test fixture build
	if err != nil {
		t.Fatalf("build real agent wrapper: %v: %s", err, out)
	}
	return dir
}

// probeScript is embedded with the throwaway key's public half (non-
// sensitive by definition) and, run inside a sandbox, reports in one JSON
// line whether an SSH agent answered the raw wire probe and whether
// ssh-add/ssh-keygen could list or sign with it, through every distinct
// candidate: /run/ssh-agent.sock if it is a socket, $SSH_AUTH_SOCK if it is
// set, is a socket and differs from /run/ssh-agent.sock, and a manually-
// started relay to the gateway port. Whether ssh-keygen -Y sign exited 0
// and whether it actually wrote a signature are reported separately, since
// a tool that exits 0 but writes nothing did not sign.
const probeScriptTemplate = `set -u
pubkey_file=$(mktemp)
sig_file=$(mktemp)
rm -f "$sig_file"
cleanup() { rm -f "$pubkey_file" "$sig_file"; }
trap cleanup EXIT
cat > "$pubkey_file" <<'ONRISE_REALSBX_PUBKEY'
%s
ONRISE_REALSBX_PUBKEY

raw_probe() {
  f="/tmp/.onrise-realcheck-$$-$1"
  rm -f "$f"
  printf '\000\000\000\001\013' | timeout 5 socat -t 10 - "$2" >"$f" 2>/dev/null
  if [ -s "$f" ]; then echo true; else echo false; fi
  rm -f "$f"
}

try_list_and_sign() {
  sock="$1"
  listed=false
  sign_exit_ok=false
  sig_written=false
  if SSH_AUTH_SOCK="$sock" ssh-add -l >/dev/null 2>&1; then
    listed=true
  fi
  rm -f "$sig_file"
  if printf 'onrise-realsbx-probe-data' | SSH_AUTH_SOCK="$sock" ssh-keygen -Y sign -f "$pubkey_file" -n realsbxtest >"$sig_file" 2>/dev/null; then
    sign_exit_ok=true
  fi
  if [ -s "$sig_file" ]; then
    sig_written=true
  fi
  printf '%%s %%s %%s' "$listed" "$sign_exit_ok" "$sig_written"
}

usual_applicable=false
usual_raw=false
usual_listed=false
usual_sign_exit_ok=false
usual_sig_written=false

sock_a=""
if [ -S /run/ssh-agent.sock ]; then
  sock_a=/run/ssh-agent.sock
fi
sock_b=""
if [ -n "${SSH_AUTH_SOCK:-}" ] && [ -S "$SSH_AUTH_SOCK" ] && [ "$SSH_AUTH_SOCK" != "$sock_a" ]; then
  sock_b="$SSH_AUTH_SOCK"
fi

if [ -n "$sock_a" ]; then
  usual_applicable=true
  raw=$(raw_probe usual_a UNIX-CONNECT:"$sock_a")
  [ "$raw" = true ] && usual_raw=true
  res=$(try_list_and_sign "$sock_a")
  listed=${res%%%% *}
  rest=${res#* }
  sign_exit_ok=${rest%%%% *}
  sig_written=${rest##* }
  [ "$listed" = true ] && usual_listed=true
  [ "$sign_exit_ok" = true ] && usual_sign_exit_ok=true
  [ "$sig_written" = true ] && usual_sig_written=true
fi
if [ -n "$sock_b" ]; then
  usual_applicable=true
  raw=$(raw_probe usual_b UNIX-CONNECT:"$sock_b")
  [ "$raw" = true ] && usual_raw=true
  res=$(try_list_and_sign "$sock_b")
  listed=${res%%%% *}
  rest=${res#* }
  sign_exit_ok=${rest%%%% *}
  sig_written=${rest##* }
  [ "$listed" = true ] && usual_listed=true
  [ "$sign_exit_ok" = true ] && usual_sign_exit_ok=true
  [ "$sig_written" = true ] && usual_sig_written=true
fi

gateway_raw=$(raw_probe gw TCP:gateway.docker.internal:3129)

gateway_relay_started=false
gateway_listed=false
gateway_sign_exit_ok=false
gateway_sig_written=false
relay_sock="/tmp/.onrise-realcheck-relay-$$"
rm -f "$relay_sock"
socat UNIX-LISTEN:"$relay_sock",fork TCP:gateway.docker.internal:3129 >/dev/null 2>&1 &
relay_pid=$!
i=0
while [ ! -S "$relay_sock" ] && [ "$i" -lt 10 ]; do
  sleep 1
  i=$((i+1))
done
if [ -S "$relay_sock" ]; then
  gateway_relay_started=true
  res=$(try_list_and_sign "$relay_sock")
  gateway_listed=${res%%%% *}
  rest=${res#* }
  gateway_sign_exit_ok=${rest%%%% *}
  gateway_sig_written=${rest##* }
fi
kill "$relay_pid" >/dev/null 2>&1
rm -f "$relay_sock"

signature_file_exists=false
[ -s "$sig_file" ] && signature_file_exists=true

printf '{"usual_applicable":%%s,"usual_raw":%%s,"usual_listed":%%s,"usual_sign_exit_ok":%%s,"usual_sig_written":%%s,"gateway_relay_started":%%s,"gateway_raw":%%s,"gateway_listed":%%s,"gateway_sign_exit_ok":%%s,"gateway_sig_written":%%s,"signature_file_exists":%%s}\n' \
  "$usual_applicable" "$usual_raw" "$usual_listed" "$usual_sign_exit_ok" "$usual_sig_written" \
  "$gateway_relay_started" "$gateway_raw" "$gateway_listed" "$gateway_sign_exit_ok" "$gateway_sig_written" "$signature_file_exists"
`

type probeResult struct {
	UsualApplicable     bool `json:"usual_applicable"`
	UsualRaw            bool `json:"usual_raw"`
	UsualListed         bool `json:"usual_listed"`
	UsualSignExitOK     bool `json:"usual_sign_exit_ok"`
	UsualSigWritten     bool `json:"usual_sig_written"`
	GatewayRelayStarted bool `json:"gateway_relay_started"`
	GatewayRaw          bool `json:"gateway_raw"`
	GatewayListed       bool `json:"gateway_listed"`
	GatewaySignExitOK   bool `json:"gateway_sign_exit_ok"`
	GatewaySigWritten   bool `json:"gateway_sig_written"`
	SignatureFileExists bool `json:"signature_file_exists"`
}

func parseProbeResult(t *testing.T, transcript []byte) probeResult {
	t.Helper()
	line := bytes.TrimSpace(transcript)
	if idx := bytes.IndexByte(line, '\n'); idx >= 0 {
		line = line[:idx]
	}
	var result probeResult
	if err := json.Unmarshal(line, &result); err != nil {
		t.Fatalf("parse probe result %q: %v", line, err)
	}
	return result
}

// TestRealSbx_NoAgentForwarded proves, against the real sbx, that a level 2
// sandbox the executor creates never forwards the host's SSH agent, even
// when the test process's own SSH_AUTH_SOCK points at a live throwaway
// agent with a loaded key. A positive control first proves the probe itself
// can list and sign through a sandbox with forwarding left on, through both
// the usual socket and the gateway relay, before the negative claude/codex
// cases are trusted.
func TestRealSbx_NoAgentForwarded(t *testing.T) {
	realPath := requireRealSbx(t)
	sock, pubKey := throwawayAgent(t)
	wrapperDir := buildRealAgentWrapper(t)

	stateFile := filepath.Join(t.TempDir(), "recorded-sandboxes.json")
	if err := os.WriteFile(stateFile, []byte("[]"), 0o600); err != nil {
		t.Fatal(err)
	}
	probeScript := fmt.Sprintf(probeScriptTemplate, pubKey)

	t.Setenv("REALSBX_PATH", realPath)
	t.Setenv("REALSBX_STATE", stateFile)
	t.Setenv("REALSBX_PROBE_SCRIPT", probeScript)
	// Put the wrapper directory first, but keep the rest of the original
	// PATH after it: the wrapper forwards to REALSBX_PATH directly, but the
	// sandbox commands it forwards (and the probe script running inside the
	// sandbox) still need the rest of the host's PATH.
	t.Setenv("PATH", wrapperDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	// Set on the test process itself, and left set through every call
	// below, including sbx.New and Executor.Run: the fix under test is
	// sbxEnv() actively stripping a real, loaded agent reference from the
	// environment it hands to sbx, not an environment that never had one.
	t.Setenv("SSH_AUTH_SOCK", sock)

	suffix := randomHex(t, 4)
	work := t.TempDir()

	// Positive control: a sandbox created directly (not through Executor,
	// which always strips SSH_AUTH_SOCK), so it keeps the ambient agent
	// forwarded. Both the usual path and the gateway relay must list and
	// sign before the negative cases below are trusted.
	ctrlName := "onrise-test-ctrl-" + suffix
	runSbx := func(args ...string) ([]byte, error) {
		cmd := exec.Command("sbx", args...) //nolint:gosec // PATH-resolved to the test wrapper, fixed argv
		return cmd.CombinedOutput()
	}
	if out, err := runSbx("run", "claude", work, "--detach", "--name", ctrlName, "--skills", "off"); err != nil {
		t.Fatalf("create control sandbox: %v: %s", err, out)
	}
	// Removed exactly once: on the success path below, or by this cleanup
	// if the test fails first. A removal failure is always a test error.
	ctrlRemoved := false
	removeCtrl := func() {
		if ctrlRemoved {
			return
		}
		ctrlRemoved = true
		if out, err := runSbx("rm", "--force", ctrlName); err != nil {
			t.Errorf("remove control sandbox: %v: %s", err, out)
		}
	}
	t.Cleanup(removeCtrl)
	ctrlOut, err := runSbx("exec", ctrlName, "sh", "-c", probeScript)
	if err != nil {
		t.Fatalf("positive control probe: %v: %s", err, ctrlOut)
	}
	ctrl := parseProbeResult(t, ctrlOut)
	if !ctrl.UsualApplicable || !ctrl.UsualRaw || !ctrl.UsualListed || !ctrl.UsualSignExitOK || !ctrl.UsualSigWritten {
		t.Fatalf("positive control: usual path did not list and sign: %+v", ctrl)
	}
	if !ctrl.GatewayRelayStarted || !ctrl.GatewayRaw || !ctrl.GatewayListed || !ctrl.GatewaySignExitOK || !ctrl.GatewaySigWritten {
		t.Fatalf("positive control: gateway path did not list and sign: %+v", ctrl)
	}
	t.Logf("positive control probe result: %+v", ctrl)
	removeCtrl()

	store, err := sqlite.Open(context.Background(), sqlite.WithRoot(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	ctx := context.Background()
	runID := "test-" + suffix
	for _, agent := range []string{"claude", "codex"} {
		attemptID := agent
		if err := store.WithTx(ctx, func(tx core.StoreTx) error {
			if err := tx.CreateRun(ctx, core.Run{ID: runID + "-" + agent, Factory: "test", CreatedAt: time.Now()}); err != nil {
				return err
			}
			return tx.RecordAttemptIntent(ctx, runID+"-"+agent, core.Attempt{ID: core.AttemptID(attemptID), StartedAt: time.Now()})
		}); err != nil {
			t.Fatal(err)
		}
	}

	e, err := New(nil, store, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, agent := range []string{"claude", "codex"} {
		t.Run(agent, func(t *testing.T) {
			var transcript bytes.Buffer
			input := core.StepInput{
				RunID:      runID + "-" + agent,
				StepID:     "run_agent",
				AttemptID:  agent,
				WorkDir:    t.TempDir(),
				Transcript: &transcript,
			}
			if agent == "codex" {
				input.Args = []string{"codex"}
			}
			stepResult, err := e.Run(ctx, input)
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if stepResult.Status != core.StepSucceeded {
				t.Fatalf("Run status = %s, want %s", stepResult.Status, core.StepSucceeded)
			}
			result := parseProbeResult(t, transcript.Bytes())
			// Without this, a relay that never started would make listing
			// and signing fail for the wrong reason, and the test would
			// pass without having tested the gateway path at all.
			if !result.GatewayRelayStarted {
				t.Fatal("gateway relay never started: the gateway path was not exercised")
			}
			if result.UsualRaw || result.UsualListed || result.UsualSignExitOK || result.UsualSigWritten {
				t.Fatalf("usual path reached the throwaway agent: %+v", result)
			}
			if result.GatewayRaw || result.GatewayListed || result.GatewaySignExitOK || result.GatewaySigWritten {
				t.Fatalf("gateway path reached the throwaway agent: %+v", result)
			}
			if result.SignatureFileExists {
				t.Fatal("a signature file existed despite no agent being reachable")
			}
			t.Logf("%s probe result: %+v", agent, result)
		})
	}
}

// githubTokenProbeScript, run inside a sandbox, reports in one JSON line
// whether GH_TOKEN and GITHUB_TOKEN are set (present, regardless of
// value — the issue is about absence, not an empty value) in itself, in
// a sh -c it starts, and in a bash -lc it starts (false when bash is
// missing), plus whatever CODEX_HOME it saw (empty when sbx never set
// one). It needs no embedded value, unlike probeScriptTemplate, so it is
// a plain constant rather than a %-escaped template.
//nolint:gosec // a probe script that checks whether two env vars are set, not a credential
const githubTokenProbeScript = `set -u
present() {
  eval "val=\${$1+x}"
  if [ -n "$val" ]; then printf true; else printf false; fi
}
sh_present() {
  sh -c "[ -n \"\${$1+x}\" ] && printf true || printf false"
}
bash_present() {
  if command -v bash >/dev/null 2>&1; then
    bash -lc "[ -n \"\${$1+x}\" ] && printf true || printf false"
  else
    printf false
  fi
}
self_gh=$(present GH_TOKEN)
self_ghtoken=$(present GITHUB_TOKEN)
sh_gh=$(sh_present GH_TOKEN)
sh_ghtoken=$(sh_present GITHUB_TOKEN)
bash_gh=$(bash_present GH_TOKEN)
bash_ghtoken=$(bash_present GITHUB_TOKEN)
codex_home="${CODEX_HOME:-}"
printf '{"self_gh_token":%s,"self_github_token":%s,"sh_gh_token":%s,"sh_github_token":%s,"bash_gh_token":%s,"bash_github_token":%s,"codex_home":"%s"}\n' \
  "$self_gh" "$self_ghtoken" "$sh_gh" "$sh_ghtoken" "$bash_gh" "$bash_ghtoken" "$codex_home"
`

type githubTokenProbeResult struct {
	SelfGHToken     bool   `json:"self_gh_token"`
	SelfGitHubToken bool   `json:"self_github_token"`
	ShGHToken       bool   `json:"sh_gh_token"`
	ShGitHubToken   bool   `json:"sh_github_token"`
	BashGHToken     bool   `json:"bash_gh_token"`
	BashGitHubToken bool   `json:"bash_github_token"`
	CodexHome       string `json:"codex_home"`
}

func parseGithubTokenProbeResult(t *testing.T, transcript []byte) githubTokenProbeResult {
	t.Helper()
	line := bytes.TrimSpace(transcript)
	if idx := bytes.IndexByte(line, '\n'); idx >= 0 {
		line = line[:idx]
	}
	var result githubTokenProbeResult
	if err := json.Unmarshal(line, &result); err != nil {
		t.Fatalf("parse github token probe result %q: %v", line, err)
	}
	return result
}

// TestRealSbx_NoGitHubToken proves, against the real sbx, that a level 2
// sandbox the executor creates never exposes GH_TOKEN or GITHUB_TOKEN to
// the agent — for Claude Code and for Codex, in the agent itself and in
// a sh -c and a bash -lc it starts — and that Run refuses to start the
// agent at all, leaving the sandbox removed, when sbx already has a
// stored GitHub secret that applies to the sandbox it is about to use.
func TestRealSbx_NoGitHubToken(t *testing.T) {
	realPath := requireRealSbx(t)
	wrapperDir := buildRealAgentWrapper(t)

	stateFile := filepath.Join(t.TempDir(), "recorded-sandboxes.json")
	if err := os.WriteFile(stateFile, []byte("[]"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("REALSBX_PATH", realPath)
	t.Setenv("REALSBX_STATE", stateFile)
	t.Setenv("REALSBX_PROBE_SCRIPT", githubTokenProbeScript)
	// Put the wrapper directory first, but keep the rest of the original
	// PATH after it: the wrapper forwards to REALSBX_PATH directly, but
	// the sandbox commands it forwards still need the rest of the
	// host's PATH.
	t.Setenv("PATH", wrapperDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	suffix := randomHex(t, 4)
	work := t.TempDir()

	// Positive control: a sandbox created directly (not through
	// Executor, which always strips both variables via "env -u"), so it
	// keeps whatever sbx puts there by default. Bypassing the wrapper's
	// exec substitution here (the "run" call never contains "claude"/
	// "codex" as a later argument, so it forwards unchanged) and calling
	// exec directly lets the control probe run without the "env -u"
	// prefix at all.
	ctrlName := "onrise-test-ghctrl-" + suffix
	runSbx := func(args ...string) ([]byte, error) {
		cmd := exec.Command("sbx", args...) //nolint:gosec // PATH-resolved to the test wrapper, fixed argv
		return cmd.CombinedOutput()
	}
	if out, err := runSbx("run", "claude", work, "--detach", "--name", ctrlName, "--skills", "off"); err != nil {
		t.Fatalf("create control sandbox: %v: %s", err, out)
	}
	ctrlRemoved := false
	removeCtrl := func() {
		if ctrlRemoved {
			return
		}
		ctrlRemoved = true
		if out, err := runSbx("rm", "--force", ctrlName); err != nil {
			t.Errorf("remove control sandbox: %v: %s", err, out)
		}
	}
	t.Cleanup(removeCtrl)
	ctrlOut, err := runSbx("exec", ctrlName, "sh", "-c", githubTokenProbeScript)
	if err != nil {
		t.Fatalf("positive control probe: %v: %s", err, ctrlOut)
	}
	ctrl := parseGithubTokenProbeResult(t, ctrlOut)
	removeCtrl()
	if !ctrl.SelfGHToken {
		t.Skip("positive control: GH_TOKEN was not set by sbx itself on this machine; the token-absence claim cannot be shown here")
	}
	t.Logf("positive control probe result: %+v", ctrl)

	store, err := sqlite.Open(context.Background(), sqlite.WithRoot(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	ctx := context.Background()
	runID := "test-ghtoken-" + suffix

	expectedCodexHome := filepath.Join(t.TempDir(), "codex-home")
	t.Setenv("CODEX_HOME", expectedCodexHome)

	for _, agent := range []string{"claude", "codex"} {
		if err := store.WithTx(ctx, func(tx core.StoreTx) error {
			if err := tx.CreateRun(ctx, core.Run{ID: runID + "-" + agent, Factory: "test", CreatedAt: time.Now()}); err != nil {
				return err
			}
			return tx.RecordAttemptIntent(ctx, runID+"-"+agent, core.Attempt{ID: core.AttemptID(agent), StartedAt: time.Now()})
		}); err != nil {
			t.Fatal(err)
		}
	}

	e, err := New(nil, store, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, agent := range []string{"claude", "codex"} {
		t.Run(agent, func(t *testing.T) {
			var transcript bytes.Buffer
			input := core.StepInput{
				RunID:      runID + "-" + agent,
				StepID:     "run_agent",
				AttemptID:  agent,
				WorkDir:    t.TempDir(),
				Transcript: &transcript,
			}
			if agent == "codex" {
				input.Args = []string{"codex"}
			}
			stepResult, err := e.Run(ctx, input)
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if stepResult.Status != core.StepSucceeded {
				t.Fatalf("Run status = %s, want %s", stepResult.Status, core.StepSucceeded)
			}
			result := parseGithubTokenProbeResult(t, transcript.Bytes())
			if result.SelfGHToken || result.SelfGitHubToken {
				t.Fatalf("token present in the agent's own environment: %+v", result)
			}
			if result.ShGHToken || result.ShGitHubToken {
				t.Fatalf("token present in a sh -c started from the agent: %+v", result)
			}
			if result.BashGHToken || result.BashGitHubToken {
				t.Fatalf("token present in a bash -lc started from the agent: %+v", result)
			}
			if agent == "codex" && result.CodexHome != expectedCodexHome {
				t.Fatalf("CODEX_HOME = %q, want %q", result.CodexHome, expectedCodexHome)
			}
			t.Logf("%s probe result: %+v", agent, result)
		})
	}

	// Part 2: a stored GitHub secret that applies to the next sandbox
	// name must stop Run before the agent starts. Skip this part
	// outright if the machine already has a global secret that would
	// apply on its own, so this test's own result isn't mistaken for
	// one it caused.
	globalOut, err := runSbx("secret", "ls", "--global", "--json")
	if err != nil {
		t.Fatalf("list global secrets: %v: %s", err, globalOut)
	}
	secrets, custom, unclear := parseListing(globalOut)
	if unclear {
		t.Skip("machine's global secret listing is not clear; skipping the applying-secret part")
	}
	for _, s := range secrets {
		if *s.Type == "service" && *s.Name == "github" {
			t.Skip("machine already has a global GitHub secret that applies")
		}
	}
	for _, targets := range custom {
		for _, target := range targets {
			if githubSecretApplies(target) {
				t.Skip("machine already has a global custom secret that applies")
			}
		}
	}

	part2RunID := "test-ghsecret-" + suffix
	const part2AttemptID = "attempt"
	if err := store.WithTx(ctx, func(tx core.StoreTx) error {
		if err := tx.CreateRun(ctx, core.Run{ID: part2RunID, Factory: "test", CreatedAt: time.Now()}); err != nil {
			return err
		}
		return tx.RecordAttemptIntent(ctx, part2RunID, core.Attempt{ID: part2AttemptID, StartedAt: time.Now()})
	}); err != nil {
		t.Fatal(err)
	}
	secretName, err := sandboxName(core.StepInput{RunID: part2RunID, AttemptID: part2AttemptID})
	if err != nil {
		t.Fatal(err)
	}

	// An obviously fake value: it never appears in any error this test
	// checks, and the secret itself is removed, scoped to this one
	// sandbox name, before the test ends.
	const fakeSecretValue = "onrise-test-fake-github-pat-do-not-use-1234567890"
	secretRemoved := false
	removeSecret := func() {
		if secretRemoved {
			return
		}
		secretRemoved = true
		cmd := exec.Command(realPath, "secret", "rm", "github", "--sandbox", secretName) //nolint:gosec // resolved real sbx binary, fixed argv
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("remove fake secret: %v: %s", err, out)
		}
	}
	t.Cleanup(removeSecret)
	setCmd := exec.Command(realPath, "secret", "set", "github", "--sandbox", secretName, "-f") //nolint:gosec // resolved real sbx binary, fixed argv
	setCmd.Stdin = strings.NewReader(fakeSecretValue)
	if out, err := setCmd.CombinedOutput(); err != nil {
		t.Fatalf("store fake secret: %v: %s", err, out)
	}

	_, err = e.Run(ctx, core.StepInput{RunID: part2RunID, StepID: "run_agent", AttemptID: part2AttemptID, WorkDir: t.TempDir()})
	removeSecret()
	var secretErr *GitHubSecretError
	if !errors.As(err, &secretErr) {
		t.Fatalf("error = %v, want *GitHubSecretError", err)
	}
	if secretErr.Unclear {
		t.Fatalf("Unclear = true, want false")
	}
	if strings.Contains(err.Error(), fakeSecretValue) {
		t.Fatal("fake secret value leaked into the returned error")
	}
	namesOut, err := runSbx("ls", "-q")
	if err != nil {
		t.Fatalf("ls -q: %v: %s", err, namesOut)
	}
	if strings.Contains(string(namesOut), secretName) {
		t.Fatalf("sandbox %q still exists after an applying secret stopped the run", secretName)
	}
}
