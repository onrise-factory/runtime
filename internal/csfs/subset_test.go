package csfs

import (
	"path/filepath"
	"testing"
)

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
