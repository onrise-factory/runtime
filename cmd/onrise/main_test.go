package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/onrise-factory/runtime/internal/csfs"
	"github.com/onrise-factory/runtime/internal/signer/file"
)

type failingWriter struct{}

func (failingWriter) Write(p []byte) (int, error) {
	return 0, errors.New("write failed")
}

func TestRun_Version(t *testing.T) {
	var stdout, stderr bytes.Buffer

	code := run([]string{"--version"}, &stdout, &stderr)

	if code != 0 {
		t.Errorf("exit code = %d, want 0", code)
	}
	if stdout.String() != "onrise dev\n" {
		t.Errorf("stdout = %q, want %q", stdout.String(), "onrise dev\n")
	}
	if stderr.String() != "" {
		t.Errorf("stderr = %q, want empty", stderr.String())
	}
}

func TestRun_VersionWriteFailure(t *testing.T) {
	var errOut bytes.Buffer

	code := run([]string{"--version"}, failingWriter{}, &errOut)

	if code != 1 {
		t.Errorf("exit code = %d, want 1", code)
	}
}

func TestRun_NoArgs(t *testing.T) {
	var stdout, stderr bytes.Buffer

	code := run(nil, &stdout, &stderr)

	if code != 2 {
		t.Errorf("exit code = %d, want 2", code)
	}
	if stdout.String() != "" {
		t.Errorf("stdout = %q, want empty", stdout.String())
	}
	if stderr.String() != usage {
		t.Errorf("stderr = %q, want usage message", stderr.String())
	}
}

func TestRun_UnknownArgs(t *testing.T) {
	var stdout, stderr bytes.Buffer

	code := run([]string{"foo"}, &stdout, &stderr)

	if code != 2 {
		t.Errorf("exit code = %d, want 2", code)
	}
	if stdout.String() != "" {
		t.Errorf("stdout = %q, want empty", stdout.String())
	}
	if stderr.String() != usage {
		t.Errorf("stderr = %q, want usage message", stderr.String())
	}
}

// loadKeyIndependently loads the key under home through the signer
// package directly, independently of whatever the CLI itself printed,
// so a test can assert the CLI's output against the real key rather
// than against a value derived from that same output.
func loadKeyIndependently(t *testing.T, home string) (keyID string, pub []byte) {
	t.Helper()

	signer, err := file.New(file.WithHome(home))
	if err != nil {
		t.Fatalf("independently load key: %v", err)
	}
	keyID, pub, err = signer.KeyID(context.Background())
	if err != nil {
		t.Fatalf("independently load key: KeyID: %v", err)
	}
	return keyID, pub
}

func TestRun_KeyPublic(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ONRISE_HOME", home)
	var stdout, stderr bytes.Buffer

	code := run([]string{"key", "public"}, &stdout, &stderr)

	if code != 0 {
		t.Errorf("exit code = %d, want 0", code)
	}
	if stderr.String() != "" {
		t.Errorf("stderr = %q, want empty", stderr.String())
	}

	wantKeyID, wantPub := loadKeyIndependently(t, home)
	want := "public key: " + hex.EncodeToString(wantPub) + "\nkey id: " + wantKeyID + "\n"
	if stdout.String() != want {
		t.Errorf("stdout = %q, want %q (the real key, loaded independently)", stdout.String(), want)
	}
}

func TestRun_KeyPublicJSON(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ONRISE_HOME", home)
	var stdout, stderr bytes.Buffer

	code := run([]string{"key", "public", "--json"}, &stdout, &stderr)

	if code != 0 {
		t.Errorf("exit code = %d, want 0", code)
	}
	if stderr.String() != "" {
		t.Errorf("stderr = %q, want empty", stderr.String())
	}

	wantKeyID, wantPub := loadKeyIndependently(t, home)
	want := `{"publicKey":"` + hex.EncodeToString(wantPub) + `","keyId":"` + wantKeyID + `"}` + "\n"
	if stdout.String() != want {
		t.Errorf("stdout = %q, want %q (the real key, loaded independently, fields publicKey then keyId)", stdout.String(), want)
	}
}

func TestRun_KeyPublic_RefusesWideMode(t *testing.T) {
	home := t.TempDir()
	keysDir := filepath.Join(home, "keys")
	if err := os.MkdirAll(keysDir, 0o700); err != nil {
		t.Fatalf("mkdir keys dir: %v", err)
	}
	keyPath := filepath.Join(keysDir, "ed25519")
	privKey := make([]byte, 64)
	if _, err := rand.Read(privKey); err != nil {
		t.Fatalf("rand.Read: %v", err)
	}
	if err := os.WriteFile(keyPath, privKey, 0o644); err != nil { //nolint:gosec // test-only: deliberately wide mode, this test asserts the CLI refuses it
		t.Fatalf("write key file: %v", err)
	}

	t.Setenv("ONRISE_HOME", home)
	var stdout, stderr bytes.Buffer

	code := run([]string{"key", "public"}, &stdout, &stderr)

	if code != 2 {
		t.Errorf("exit code = %d, want 2", code)
	}
	if stdout.String() != "" {
		t.Errorf("stdout = %q, want empty", stdout.String())
	}

	resolved, err := filepath.EvalSymlinks(keyPath)
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}
	wantStderr := "signer: key file " + resolved + " has mode 0644, want 0600 or narrower; fix it with: chmod 0600 " + resolved + "\n"
	if stderr.String() != wantStderr {
		t.Errorf("stderr = %q, want %q", stderr.String(), wantStderr)
	}
}

func TestRun_KeyPublic_CorruptKeyExitsOne(t *testing.T) {
	home := t.TempDir()
	keysDir := filepath.Join(home, "keys")
	if err := os.MkdirAll(keysDir, 0o700); err != nil {
		t.Fatalf("mkdir keys dir: %v", err)
	}
	keyPath := filepath.Join(keysDir, "ed25519")
	malformed := make([]byte, 64)
	if _, err := rand.Read(malformed); err != nil {
		t.Fatalf("rand.Read: %v", err)
	}
	if err := os.WriteFile(keyPath, malformed, 0o600); err != nil {
		t.Fatalf("write malformed key file: %v", err)
	}

	t.Setenv("ONRISE_HOME", home)
	var stdout, stderr bytes.Buffer

	code := run([]string{"key", "public"}, &stdout, &stderr)

	if code != 1 {
		t.Errorf("exit code = %d, want 1", code)
	}
	if stdout.String() != "" {
		t.Errorf("stdout = %q, want empty", stdout.String())
	}
	if stderr.String() == "" {
		t.Error("stderr = empty, want the corrupt-key refusal message")
	}
}

// badSandboxConfigs are the executor.sandbox shapes AC2 (and the
// explicit-null/empty follow-up) name as invalid, each written as
// config.yaml under a fresh ONRISE_HOME.
var badSandboxConfigs = map[string]string{
	"quoted string": "executor:\n  sandbox: \"1\"\n",
	"float":         "executor:\n  sandbox: 1.5\n",
	"negative":      "executor:\n  sandbox: -1\n",
	"out of range":  "executor:\n  sandbox: 3\n",
	"explicit null": "executor:\n  sandbox: null\n",
	"tilde null":    "executor:\n  sandbox: ~\n",
	"empty value":   "executor:\n  sandbox:\n",
}

func TestRun_Validate_InvalidSandboxExitsTwo(t *testing.T) {
	for name, seed := range badSandboxConfigs {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			configPath := filepath.Join(home, "config.yaml")
			if err := os.WriteFile(configPath, []byte(seed), 0o600); err != nil {
				t.Fatalf("WriteFile: %v", err)
			}
			t.Setenv("ONRISE_HOME", home)

			dir := t.TempDir()
			writeValidTree(t, dir)

			var stdout, stderr bytes.Buffer
			code := run([]string{"validate", dir}, &stdout, &stderr)

			if code != 2 {
				t.Errorf("exit code = %d, want 2", code)
			}
			if stdout.String() != "" {
				t.Errorf("stdout = %q, want empty", stdout.String())
			}
			got := stderr.String()
			for _, want := range []string{configPath, "executor.sandbox", "0, 1, 2"} {
				if !strings.Contains(got, want) {
					t.Errorf("stderr = %q, want it to contain %q", got, want)
				}
			}
		})
	}
}

func TestRun_KeyPublic_InvalidSandboxExitsTwo(t *testing.T) {
	for name, seed := range badSandboxConfigs {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			configPath := filepath.Join(home, "config.yaml")
			if err := os.WriteFile(configPath, []byte(seed), 0o600); err != nil {
				t.Fatalf("WriteFile: %v", err)
			}
			t.Setenv("ONRISE_HOME", home)

			var stdout, stderr bytes.Buffer
			code := run([]string{"key", "public"}, &stdout, &stderr)

			if code != 2 {
				t.Errorf("exit code = %d, want 2", code)
			}
			if stdout.String() != "" {
				t.Errorf("stdout = %q, want empty", stdout.String())
			}
			got := stderr.String()
			for _, want := range []string{configPath, "executor.sandbox", "0, 1, 2"} {
				if !strings.Contains(got, want) {
					t.Errorf("stderr = %q, want it to contain %q", got, want)
				}
			}

			if _, err := os.Stat(filepath.Join(home, "keys", "ed25519")); err == nil {
				t.Error("key file was created under ONRISE_HOME despite the invalid executor.sandbox value")
			}
		})
	}
}

func TestRun_Validate_Supported_UnaffectedByInvalidSandbox(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte("executor:\n  sandbox: 3\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	t.Setenv("ONRISE_HOME", home)

	var stdout, stderr bytes.Buffer
	code := run([]string{"validate", "--supported"}, &stdout, &stderr)

	if code != 0 {
		t.Errorf("exit code = %d, want 0", code)
	}
	if stderr.String() != "" {
		t.Errorf("stderr = %q, want empty", stderr.String())
	}
}

func TestBuild_VersionLdflags(t *testing.T) {
	binPath := filepath.Join(t.TempDir(), "onrise")

	buildCmd := exec.Command("go", "build", "-ldflags", "-X main.version=v0.0.1", "-o", binPath, ".") //nolint:gosec // test-only: fixed args plus a t.TempDir() path, no attacker-controlled input
	buildCmd.Dir = "."
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("build failed: %v\n%s", err, out)
	}

	runCmd := exec.Command(binPath, "--version") //nolint:gosec // test-only: binPath is the binary this test just built under t.TempDir()
	out, err := runCmd.Output()
	if err != nil {
		t.Fatalf("run failed: %v", err)
	}
	if string(out) != "onrise v0.0.1\n" {
		t.Errorf("output = %q, want %q", string(out), "onrise v0.0.1\n")
	}
}

func writeValidTree(t *testing.T, dir string) {
	t.Helper()
	root := []byte("csfsVersion: \"0.1\"\n" +
		"name: test-factory\n" +
		"repositories:\n" +
		"  - owner: acme\n" +
		"    name: repo\n" +
		"agentDefaults:\n" +
		"  model: claude-sonnet-4-6\n" +
		"pipeline:\n" +
		"  agent: lead\n" +
		"  start:\n" +
		"    to: work\n" +
		"  stages:\n" +
		"    work:\n" +
		"      agent: lead\n" +
		"      prompt: Do the work.\n" +
		"      to: end\n")
	if err := os.WriteFile(filepath.Join(dir, "software-factory.yaml"), root, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "agents", "lead"), 0o750); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	agent := []byte("---\nrole: lead\n---\nLead agent.\n")
	if err := os.WriteFile(filepath.Join(dir, "agents", "lead", "agent.md"), agent, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
}

func TestRun_Validate_ValidTreeExitsZero(t *testing.T) {
	dir := t.TempDir()
	writeValidTree(t, dir)
	t.Setenv("ONRISE_HOME", t.TempDir())

	var stdout, stderr bytes.Buffer
	code := run([]string{"validate", dir}, &stdout, &stderr)

	if code != 0 {
		t.Errorf("exit code = %d, want 0", code)
	}
	if stderr.String() != "" {
		t.Errorf("stderr = %q, want empty", stderr.String())
	}
}

func TestRun_Validate_SupportedListsBothSupportedAndRejected(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"validate", "--supported"}, &stdout, &stderr)

	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	if stderr.String() != "" {
		t.Errorf("stderr = %q, want empty", stderr.String())
	}
	out := stdout.String()
	if !strings.Contains(out, "Supported:") || !strings.Contains(out, "Rejected:") {
		t.Fatalf("stdout = %q, want both Supported: and Rejected: headers", out)
	}
	for _, item := range csfs.SupportedSubset {
		if !strings.Contains(out, item.Name) {
			t.Errorf("stdout missing item %q", item.Name)
		}
	}
}

func TestRun_Validate_JSONFlagPrintsArray(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"validate", "--supported", "--json"}, &stdout, &stderr)

	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}

	var items []struct {
		Name      string `json:"name"`
		Supported bool   `json:"supported"`
		Field     string `json:"field"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &items); err != nil {
		t.Fatalf("Unmarshal: %v, stdout = %s", err, stdout.String())
	}
	if len(items) != len(csfs.SupportedSubset) {
		t.Fatalf("items = %d, want %d", len(items), len(csfs.SupportedSubset))
	}
	for i, item := range items {
		want := csfs.SupportedSubset[i]
		if item.Name != want.Name || item.Supported != want.Supported || item.Field != want.Field {
			t.Errorf("items[%d] = %+v, want %+v", i, item, want)
		}
	}
}

func TestRun_Validate_JSONFlagPrintsErrorsArray(t *testing.T) {
	dir := filepath.Join("..", "..", "internal", "csfs", "testdata", "invalid", "schema-violation")
	t.Setenv("ONRISE_HOME", t.TempDir())

	var stdout, stderr bytes.Buffer
	code := run([]string{"validate", dir, "--json"}, &stdout, &stderr)

	if code != 1 {
		t.Fatalf("exit code = %d, want 1 (stdout=%q stderr=%q)", code, stdout.String(), stderr.String())
	}
	if stderr.String() != "" {
		t.Errorf("stderr = %q, want empty", stderr.String())
	}

	var items []struct {
		File         string `json:"file"`
		InstancePath string `json:"instancePath"`
		Message      string `json:"message"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &items); err != nil {
		t.Fatalf("Unmarshal: %v, stdout = %s", err, stdout.String())
	}
	if len(items) == 0 {
		t.Fatalf("items = %v, want at least one", items)
	}
	for _, item := range items {
		if item.File == "" || item.Message == "" {
			t.Errorf("item = %+v, want non-empty file and message", item)
		}
	}
}

func TestRun_Validate_JSONFlagPrintsUnsupportedArray(t *testing.T) {
	dir := filepath.Join("..", "..", "internal", "csfs", "testdata", "unsupported", "secrets")
	t.Setenv("ONRISE_HOME", t.TempDir())

	var stdout, stderr bytes.Buffer
	code := run([]string{"validate", dir, "--json"}, &stdout, &stderr)

	if code != 1 {
		t.Fatalf("exit code = %d, want 1 (stdout=%q stderr=%q)", code, stdout.String(), stderr.String())
	}
	if stderr.String() != "" {
		t.Errorf("stderr = %q, want empty", stderr.String())
	}

	var items []struct {
		File  string `json:"file"`
		Field string `json:"field"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &items); err != nil {
		t.Fatalf("Unmarshal: %v, stdout = %s", err, stdout.String())
	}
	want := []struct {
		File  string `json:"file"`
		Field string `json:"field"`
	}{{File: "software-factory.yaml", Field: "secrets"}}
	if len(items) != len(want) || items[0] != want[0] {
		t.Errorf("items = %+v, want %+v", items, want)
	}
}

func TestRun_Validate_NoRootExitsTwoWithExactMessage(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ONRISE_HOME", t.TempDir())

	var stdout, stderr bytes.Buffer
	code := run([]string{"validate", dir}, &stdout, &stderr)

	if code != 2 {
		t.Errorf("exit code = %d, want 2", code)
	}
	want := "no software-factory.yaml at " + dir + "\n"
	if stderr.String() != want {
		t.Errorf("stderr = %q, want %q", stderr.String(), want)
	}
	if stdout.String() != "" {
		t.Errorf("stdout = %q, want empty", stdout.String())
	}
}

func TestRun_Validate_InvalidTreeFixtures(t *testing.T) {
	tests := []struct {
		name    string
		fixture string
	}{
		{"SchemaViolation", "schema-violation"},
		{"DuplicateKey", "duplicate-key"},
		{"Symlink", "symlink"},
		{"BadCSFSVersion", "bad-csfsversion"},
	}
	lineRe := regexp.MustCompile(`^[^\n]+: [^\n]*: .+$`)

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := filepath.Join("..", "..", "internal", "csfs", "testdata", "invalid", tt.fixture)
			t.Setenv("ONRISE_HOME", t.TempDir())

			var stdout, stderr bytes.Buffer
			code := run([]string{"validate", dir}, &stdout, &stderr)

			if code != 1 {
				t.Fatalf("exit code = %d, want 1 (stdout=%q stderr=%q)", code, stdout.String(), stderr.String())
			}
			if stderr.String() != "" {
				t.Errorf("stderr = %q, want empty", stderr.String())
			}
			out := strings.TrimRight(stdout.String(), "\n")
			if out == "" {
				t.Fatalf("stdout = %q, want at least one error line", stdout.String())
			}
			for _, line := range strings.Split(out, "\n") {
				if !lineRe.MatchString(line) {
					t.Errorf("line %q does not match <file>: <instancePath>: <message> shape", line)
				}
				if strings.HasPrefix(line, "unsupported:") {
					t.Errorf("line %q unexpectedly looks like a subset-rejection line", line)
				}
			}
		})
	}
}

func TestRun_Validate_UnsupportedFixtures(t *testing.T) {
	tests := []struct {
		name    string
		fixture string
		want    string
	}{
		{"CompoundStage", "compound-stages", "unsupported: software-factory.yaml: stages/work/stages"},
		{"Import", "import", "unsupported: software-factory.yaml: import"},
		{"AgentFrom", "agent-from", "unsupported: software-factory.yaml: stages/work/agentFrom"},
		{"ConditionalEdge", "conditional-edges", "unsupported: software-factory.yaml: stages/work/to"},
		{"FanOutEdge", "fan-out-edges", "unsupported: software-factory.yaml: stages/work/to"},
		{"JoinEdge", "join-edges", "unsupported: software-factory.yaml: stages/work/to"},
		{"ExternalEventEdge", "external-event-edges", "unsupported: software-factory.yaml: stages/work/to"},
		{"ClosesOn", "closes-on", "unsupported: software-factory.yaml: pipeline/closesOn"},
		{"ApprovalWhen", "approval-when", "unsupported: software-factory.yaml: stages/work/approvals/sign/when"},
		{"EnvironmentsDir", "environments-dir", "unsupported: environments: environments"},
		{"WebhooksDir", "webhooks-dir", "unsupported: webhooks: webhooks"},
		{"EvaluatorsDir", "evaluators-dir", "unsupported: evaluators: evaluators"},
		{"TrialsDir", "trials-dir", "unsupported: trials: trials"},
		{"PolicyHooks", "policy-hooks", "unsupported: software-factory.yaml: policyHooks"},
		{"McpServers", "mcp-servers", "unsupported: software-factory.yaml: mcpServers"},
		{"Secrets", "secrets", "unsupported: software-factory.yaml: secrets"},
		{"NetworkPolicy", "network-policy", "unsupported: software-factory.yaml: networkPolicy"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := filepath.Join("..", "..", "internal", "csfs", "testdata", "unsupported", tt.fixture)
			t.Setenv("ONRISE_HOME", t.TempDir())

			var stdout, stderr bytes.Buffer
			code := run([]string{"validate", dir}, &stdout, &stderr)

			if code != 1 {
				t.Fatalf("exit code = %d, want 1 (stdout=%q stderr=%q)", code, stdout.String(), stderr.String())
			}
			got := strings.TrimRight(stdout.String(), "\n")
			if got != tt.want {
				t.Errorf("stdout = %q, want %q", got, tt.want)
			}
		})
	}
}
