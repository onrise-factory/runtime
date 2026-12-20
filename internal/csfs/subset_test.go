package csfs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func loadHarnessModelCase(t *testing.T, defaults, agent string) (Factory, Errors, []UnsupportedError, error) {
	t.Helper()
	root := t.TempDir()
	doc := "csfsVersion: \"0.1\"\nname: test-factory\nrepositories:\n  - owner: acme\n    name: repo\nagentDefaults:\n" + defaults + "\npipeline:\n  agent: lead\n  start:\n    to: work\n  stages:\n    work:\n      agent: lead\n      prompt: Do the work.\n      to: end\n"
	if err := os.WriteFile(filepath.Join(root, "software-factory.yaml"), []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "agents", "lead")
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "agent.md"), []byte("---\nrole: lead\n"+agent+"---\nBody.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(root, t.TempDir())
}

func TestSupportedSubset_ListsRecognizedHarnessModelValues(t *testing.T) {
	for _, item := range SupportedSubset {
		if strings.Contains(item.Name, "harness") || strings.Contains(item.Name, "model") {
			for _, value := range []string{"claude-code", "codex", "claude-", "gpt-", "codex-"} {
				if !strings.Contains(item.Name, value) {
					t.Errorf("supported entry %q does not name %q", item.Name, value)
				}
			}
			if !strings.Contains(item.Name, "bare model") || !strings.Contains(item.Name, "harness.type") {
				t.Errorf("supported entry %q must distinguish bare model and harness.type", item.Name)
			}
			return
		}
	}
	t.Fatal("no supported harness/model entry")
}

func TestLoad_HarnessModelNearMisses(t *testing.T) {
	for _, tt := range []struct{ name, defaults, field string }{
		{"HarnessMixedCase", "  harness:\n    type: Claude-Code\n    model: nested-anything", "harness.type: Claude-Code"},
		{"HarnessUpperCase", "  harness:\n    type: CODEX\n    model: nested-anything", "harness.type: CODEX"},
		{"HarnessLeadingSpace", "  harness:\n    type: \" claude-code\"\n    model: nested-anything", "harness.type:  claude-code"},
		{"ModelMixedCase", "  model: Claude-sonnet", "model: Claude-sonnet"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, errs, unsupported, err := loadHarnessModelCase(t, tt.defaults, "")
			if err != nil || len(errs) != 0 || len(unsupported) != 1 {
				t.Fatalf("err=%v schema=%v unsupported=%v", err, errs, unsupported)
			}
			if got := unsupported[0]; got.File != rootDocFile || got.Field != tt.field {
				t.Errorf("unsupported=%+v, want file=%q field=%q", got, rootDocFile, tt.field)
			}
		})
	}
}

func TestLoad_RecognizedHarnessAndBareModelValues(t *testing.T) {
	for _, tt := range []struct{ name, defaults, agent string }{
		{"ClaudePrefix", "  model: claude-", ""},
		{"GPTPrefix", "  model: gpt-5", ""},
		{"CodexPrefix", "  model: codex-next", ""},
		{"DefaultCodexHarness", "  harness:\n    type: codex\n    model: arbitrary-nested", ""},
		{"AgentClaudeHarness", "  model: gpt-5", "harness:\n  type: claude-code\n  model: arbitrary-nested\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, errs, unsupported, err := loadHarnessModelCase(t, tt.defaults, tt.agent)
			if err != nil || len(errs) != 0 || len(unsupported) != 0 {
				t.Errorf("err=%v schema=%v unsupported=%v", err, errs, unsupported)
			}
		})
	}
}

func TestLoad_HarnessOverrideWithoutType(t *testing.T) {
	factory, errs, unsupported, err := loadHarnessModelCase(t,
		"  harness:\n    type: codex\n    model: default-nested",
		"harness:\n  model: override-nested\n")
	if err != nil || len(errs) != 0 || len(unsupported) != 0 {
		t.Fatalf("err=%v schema=%v unsupported=%v", err, errs, unsupported)
	}
	if got := factory.Pipeline.LeadAgent.Harness; got.Type != "codex" || got.Model != "override-nested" {
		t.Errorf("resolved harness=%+v, want inherited codex and override-nested", got)
	}
}

func TestLoad_UnsupportedHarnessAndBareModelValues(t *testing.T) {
	tests := []struct{ name, fixture, file, field string }{
		{"DefaultsHarness", "defaults-harness", "software-factory.yaml", "harness.type: unknown"},
		{"AgentHarness", "agent-harness", "agents/other/agent.md", "harness.type: unknown"},
		{"DefaultsModel", "defaults-model", "software-factory.yaml", "model: unknown"},
		{"AgentModel", "agent-model", "agents/other/agent.md", "model: unknown"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, errs, unsupported, err := Load(filepath.Join("testdata", "unsupported", tt.fixture), t.TempDir())
			if err != nil || len(errs) != 0 {
				t.Fatalf("Load: err=%v, schema errors=%v", err, errs)
			}
			if len(unsupported) != 1 {
				t.Fatalf("unsupported=%v, want one", unsupported)
			}
			got := unsupported[0]
			if got.File != tt.file || got.Field != tt.field || !strings.HasPrefix(got.String(), "unsupported:") {
				t.Errorf("unsupported=%+v (%s), want file=%q field=%q and unsupported: prefix", got, got.String(), tt.file, tt.field)
			}
		})
	}
}

func TestUnsupportedIn_ReportsField(t *testing.T) {
	tests := []struct {
		name      string
		fixture   string
		wantFile  string
		wantField string
	}{
		{"CompoundStage", "compound-stages", "software-factory.yaml", "stages/work/stages"},
		{"Import", "import", "software-factory.yaml", "import"},
		{"AgentFrom", "agent-from", "software-factory.yaml", "stages/work/agentFrom"},
		{"ConditionalEdge", "conditional-edges", "software-factory.yaml", "stages/work/to"},
		{"FanOutEdge", "fan-out-edges", "software-factory.yaml", "stages/work/to"},
		{"JoinEdge", "join-edges", "software-factory.yaml", "stages/work/to"},
		{"ExternalEventEdge", "external-event-edges", "software-factory.yaml", "stages/work/to"},
		{"ClosesOn", "closes-on", "software-factory.yaml", "pipeline/closesOn"},
		{"ApprovalWhen", "approval-when", "software-factory.yaml", "stages/work/approvals/sign/when"},
		{"EnvironmentsDir", "environments-dir", "environments", "environments"},
		{"WebhooksDir", "webhooks-dir", "webhooks", "webhooks"},
		{"EvaluatorsDir", "evaluators-dir", "evaluators", "evaluators"},
		{"TrialsDir", "trials-dir", "trials", "trials"},
		{"PolicyHooks", "policy-hooks", "software-factory.yaml", "policyHooks"},
		{"McpServers", "mcp-servers", "software-factory.yaml", "mcpServers"},
		{"Secrets", "secrets", "software-factory.yaml", "secrets"},
		{"NetworkPolicy", "network-policy", "software-factory.yaml", "networkPolicy"},
		{"FanOutStartEdge", "fan-out-start-edge", "software-factory.yaml", "pipeline/start/to"},
		{"ConditionalStartEdge", "conditional-start-edge", "software-factory.yaml", "pipeline/start/to"},
		{"JoinStartEdge", "join-start-edge", "software-factory.yaml", "pipeline/start/to"},
		{"ExternalEventStartEdge", "external-event-start-edge", "software-factory.yaml", "pipeline/start/to"},
		{"AgentImport", "agent-import", "agents/other/agent.md", "import"},
		{"AgentSecrets", "agent-secrets", "agents/other/agent.md", "secrets"},
		{"AgentMcpServers", "agent-mcp-servers", "agents/other/agent.md", "mcpServers"},
		{"AgentPolicyHooks", "agent-policy-hooks", "agents/other/agent.md", "policyHooks"},
		{"AgentNetworkPolicy", "agent-network-policy", "agents/other/agent.md", "networkPolicy"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := filepath.Join("testdata", "unsupported", tt.fixture)

			_, errs, unsupported, err := Load(dir, t.TempDir())
			if err != nil {
				t.Fatalf("Load: unexpected error %v", err)
			}
			if len(errs) != 0 {
				t.Fatalf("Load errs = %v, want empty", errs)
			}
			if len(unsupported) != 1 {
				t.Fatalf("Load unsupported = %v, want exactly one entry", unsupported)
			}

			got := unsupported[0]
			if got.File != tt.wantFile {
				t.Errorf("unsupported[0].File = %q, want %q", got.File, tt.wantFile)
			}
			if got.Field != tt.wantField {
				t.Errorf("unsupported[0].Field = %q, want %q", got.Field, tt.wantField)
			}
		})
	}
}

func TestSupportedSubset_DrivesRejectionAndSupportedListing(t *testing.T) {
	original := SupportedSubset
	defer func() { SupportedSubset = original }()

	SupportedSubset = []SubsetItem{{Name: "probe-item", Supported: false, Field: "probe-field"}}

	if got := fieldFor("probe-item"); got != "probe-field" {
		t.Errorf("fieldFor(%q) = %q, want %q: --supported must read the live SupportedSubset value, not a copy", "probe-item", got, "probe-field")
	}
	if !isRejected("probe-item") {
		t.Errorf("isRejected(%q) = false, want true: the rejection walk must read the live SupportedSubset value, not a copy", "probe-item")
	}

	SupportedSubset = original

	dir := filepath.Join("testdata", "unsupported", "secrets")
	_, errs, unsupported, err := Load(dir, t.TempDir())
	if err != nil {
		t.Fatalf("Load: unexpected error %v", err)
	}
	if len(errs) != 0 {
		t.Fatalf("Load errs = %v, want empty", errs)
	}
	if len(unsupported) != 1 {
		t.Fatalf("baseline: Load unsupported = %v, want exactly one entry before flipping secrets to supported", unsupported)
	}

	patched := append([]SubsetItem(nil), SupportedSubset...)
	for i := range patched {
		if patched[i].Name == "secrets" {
			patched[i].Supported = true
		}
	}
	SupportedSubset = patched

	_, errs, unsupported, err = Load(dir, t.TempDir())
	if err != nil {
		t.Fatalf("Load: unexpected error %v", err)
	}
	if len(errs) != 0 {
		t.Fatalf("Load errs = %v, want empty", errs)
	}
	if len(unsupported) != 0 {
		t.Errorf("after flipping secrets' Supported to true, Load unsupported = %v, want empty: the rejection walk must consult SupportedSubset, not a hardcoded check", unsupported)
	}
}

func TestUnsupportedToEdge_ClassifiesEveryCategoryIndependently(t *testing.T) {
	original := SupportedSubset
	defer func() { SupportedSubset = original }()

	dir := filepath.Join("testdata", "unsupported", "mixed-fan-out-conditional-edge")

	// Baseline: both fan-out and conditional edges are rejected, and
	// this edge belongs to both categories at once, so both must be
	// reported rather than the walk stopping at whichever it checks
	// first.
	_, errs, unsupported, err := Load(dir, t.TempDir())
	if err != nil {
		t.Fatalf("Load: unexpected error %v", err)
	}
	if len(errs) != 0 {
		t.Fatalf("Load errs = %v, want empty", errs)
	}
	if len(unsupported) != 2 {
		t.Fatalf("baseline: Load unsupported = %v, want exactly two entries (one per rejected category this edge belongs to)", unsupported)
	}
	for _, u := range unsupported {
		if u.File != "software-factory.yaml" || u.Field != "stages/work/to" {
			t.Errorf("baseline: unsupported entry = %+v, want {software-factory.yaml stages/work/to}", u)
		}
	}

	// Flip only fan-out edges to supported. The edge still belongs to
	// the still-rejected conditional category, so it must still be
	// reported — marking fan-out supported must not also admit a
	// fan-out edge that carries `when`.
	patched := append([]SubsetItem(nil), SupportedSubset...)
	for i := range patched {
		if patched[i].Name == "fan-out edges" {
			patched[i].Supported = true
		}
	}
	SupportedSubset = patched

	_, errs, unsupported, err = Load(dir, t.TempDir())
	if err != nil {
		t.Fatalf("Load: unexpected error %v", err)
	}
	if len(errs) != 0 {
		t.Fatalf("Load errs = %v, want empty", errs)
	}
	if len(unsupported) != 1 {
		t.Fatalf("after flipping fan-out edges to supported: Load unsupported = %v, want exactly one entry (the still-rejected conditional category)", unsupported)
	}
	if got := unsupported[0]; got.File != "software-factory.yaml" || got.Field != "stages/work/to" {
		t.Errorf("unsupported[0] = %+v, want {software-factory.yaml stages/work/to}", got)
	}
}
