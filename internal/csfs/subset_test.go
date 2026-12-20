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

func TestSupportedSubset_SupportedAndRejectionReadSameValue(t *testing.T) {
	original := SupportedSubset
	defer func() { SupportedSubset = original }()

	SupportedSubset = []SubsetItem{{Name: "probe-item", Supported: false, Field: "probe-field"}}

	if got := fieldFor("probe-item"); got != "probe-field" {
		t.Errorf("fieldFor(%q) = %q, want %q: the rejection walk must read the live SupportedSubset value, not a copy", "probe-item", got, "probe-field")
	}
}
