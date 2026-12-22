package csfs

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	yaml "go.yaml.in/yaml/v3"
)

func TestLoad_LinearPipeline_MapsStagesInPathOrder(t *testing.T) {
	dir := filepath.Join("testdata", "valid", "linear-two-stage")

	factory, errs, unsupported, err := Load(dir, t.TempDir())
	if err != nil {
		t.Fatalf("Load: unexpected error %v", err)
	}
	if len(errs) != 0 {
		t.Fatalf("Load errs = %v, want empty", errs)
	}
	if len(unsupported) != 0 {
		t.Fatalf("Load unsupported = %v, want empty", unsupported)
	}

	gotNames := make([]string, len(factory.Pipeline.Stages))
	for i, s := range factory.Pipeline.Stages {
		gotNames[i] = s.Name
	}
	wantNames := []string{"draft", "review"}
	if len(gotNames) != len(wantNames) {
		t.Fatalf("stage names = %v, want %v", gotNames, wantNames)
	}
	for i := range wantNames {
		if gotNames[i] != wantNames[i] {
			t.Fatalf("stage names = %v, want %v", gotNames, wantNames)
		}
	}

	review := factory.Pipeline.Stages[1]
	if len(review.Approvals) != 1 || review.Approvals[0].Name != "diff_signoff" {
		t.Errorf("review.Approvals = %+v, want one gate named diff_signoff", review.Approvals)
	}
	if len(review.Checks) != 1 || review.Checks[0].Name != "lint" {
		t.Errorf("review.Checks = %+v, want one check named lint", review.Checks)
	}

	golden, err := os.ReadFile(filepath.Join(dir, "golden.json")) //nolint:gosec // dir is a fixed testdata path, not external input
	if err != nil {
		t.Fatalf("ReadFile golden: %v", err)
	}
	var want Factory
	if err := json.Unmarshal(golden, &want); err != nil {
		t.Fatalf("Unmarshal golden: %v", err)
	}

	gotJSON, err := json.MarshalIndent(factory, "", "  ")
	if err != nil {
		t.Fatalf("Marshal factory: %v", err)
	}
	wantJSON, err := json.MarshalIndent(want, "", "  ")
	if err != nil {
		t.Fatalf("Marshal want: %v", err)
	}
	if !bytes.Equal(gotJSON, wantJSON) {
		t.Errorf("factory JSON mismatch:\ngot:  %s\nwant: %s", gotJSON, wantJSON)
	}
}

func TestLoad_MultiStageWithApprovalsChecksAndHoldout_MapsFactory(t *testing.T) {
	dir := filepath.Join("testdata", "valid", "multi-stage-holdout")
	onriseHome := t.TempDir()

	suiteDir := filepath.Join(onriseHome, "scenarios", "multi-stage-factory", "regression")
	writeFile(t, filepath.Join(suiteDir, "suite.yaml"), "name: regression\nminSatisfaction: 0.9\ncases: [smoke]\n")
	writeFile(t, filepath.Join(suiteDir, "cases", "smoke.yaml"),
		"title: Smoke case\nacceptance: It still works.\ncommand: make test\n")

	factory, errs, unsupported, err := Load(dir, onriseHome)
	if err != nil {
		t.Fatalf("Load: unexpected error %v", err)
	}
	if len(errs) != 0 {
		t.Fatalf("Load errs = %v, want empty", errs)
	}
	if len(unsupported) != 0 {
		t.Fatalf("Load unsupported = %v, want empty", unsupported)
	}

	stages := factory.Pipeline.Stages
	if len(stages) != 3 {
		t.Fatalf("Stages = %v, want exactly three", stages)
	}
	evaluate := stages[2]
	if evaluate.Name != "evaluate" {
		t.Fatalf("Stages[2].Name = %q, want %q", evaluate.Name, "evaluate")
	}
	if evaluate.Holdout == nil {
		t.Fatalf("Stages[2].Holdout = nil, want a binding")
	}
	if evaluate.Holdout.Suite != "regression" || !evaluate.Holdout.HasMinSatisfaction || evaluate.Holdout.MinSatisfaction != 0.9 {
		t.Errorf("Stages[2].Holdout = %+v, want Suite=regression MinSatisfaction=0.9", evaluate.Holdout)
	}

	golden, err := os.ReadFile(filepath.Join(dir, "golden.json")) //nolint:gosec // dir is a fixed testdata path, not external input
	if err != nil {
		t.Fatalf("ReadFile golden: %v", err)
	}
	var want Factory
	if err := json.Unmarshal(golden, &want); err != nil {
		t.Fatalf("Unmarshal golden: %v", err)
	}

	gotJSON, err := json.MarshalIndent(factory, "", "  ")
	if err != nil {
		t.Fatalf("Marshal factory: %v", err)
	}
	wantJSON, err := json.MarshalIndent(want, "", "  ")
	if err != nil {
		t.Fatalf("Marshal want: %v", err)
	}
	if !bytes.Equal(gotJSON, wantJSON) {
		t.Errorf("factory JSON mismatch:\ngot:  %s\nwant: %s", gotJSON, wantJSON)
	}
}

func TestResolveAgent_AgentLevelModelOverridesDefaultHarness(t *testing.T) {
	defaults, err := parseYAMLDocument([]byte("harness:\n  type: claude-code\n  model: claude-opus-4-6\n"))
	if err != nil {
		t.Fatalf("parseYAMLDocument defaults: %v", err)
	}
	override, err := parseYAMLDocument([]byte("role: lead\nmodel: gpt-5\n"))
	if err != nil {
		t.Fatalf("parseYAMLDocument override: %v", err)
	}

	agent := resolveAgent(defaults, override)

	if agent.Model != "gpt-5" {
		t.Errorf("Model = %q, want %q", agent.Model, "gpt-5")
	}
	if !reflect.DeepEqual(agent.Harness, Harness{}) {
		t.Errorf("Harness = %+v, want zero value", agent.Harness)
	}
}

func TestResolveAgent_HarnessReasoningLevelNullWipesInherited(t *testing.T) {
	defaults, err := parseYAMLDocument([]byte(
		"harness:\n  type: claude-code\n  model: claude-opus-4-6\n  reasoningLevel: high\n  auth:\n    source: environment\n",
	))
	if err != nil {
		t.Fatalf("parseYAMLDocument defaults: %v", err)
	}
	override, err := parseYAMLDocument([]byte("role: lead\nharness:\n  reasoningLevel: null\n"))
	if err != nil {
		t.Fatalf("parseYAMLDocument override: %v", err)
	}

	agent := resolveAgent(defaults, override)

	want := Harness{Type: "claude-code", Model: "claude-opus-4-6", ReasoningLevel: "", Auth: "environment"}
	if agent.Harness.Type != want.Type || agent.Harness.Model != want.Model ||
		agent.Harness.ReasoningLevel != want.ReasoningLevel || agent.Harness.Auth != want.Auth {
		t.Errorf("Harness = %+v, want %+v", agent.Harness, want)
	}
}

const minimalFactoryYAML = `csfsVersion: "0.1"
name: test-factory
repositories:
  - owner: acme
    name: repo
agentDefaults:
  model: claude-sonnet-4-6
pipeline:
  agent: lead
  start:
    to: work
  stages:
    work:
      agent: lead
      prompt:
        file: ` + "%s" + `
      to: end
`

func TestLoad_PromptFileTraversal_Rejected(t *testing.T) {
	base := t.TempDir()
	writeFile(t, filepath.Join(base, "outside.md"), "outside secret")

	root := filepath.Join(base, "factory")
	writeFile(t, filepath.Join(root, "software-factory.yaml"), fmt.Sprintf(minimalFactoryYAML, "../outside.md"))
	writeFile(t, filepath.Join(root, "agents", "lead", "agent.md"), "---\nrole: lead\n---\nBody.\n")

	_, errs, unsupported, err := Load(root, t.TempDir())
	if err == nil {
		t.Fatalf("Load: want error for a prompt file escaping the CSFS root, got errs=%v unsupported=%v", errs, unsupported)
	}
}

func TestLoad_PromptFileSymlinkEscape_Rejected(t *testing.T) {
	base := t.TempDir()
	outsideDir := filepath.Join(base, "outside")
	if err := os.MkdirAll(outsideDir, 0o750); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	outsideFile := filepath.Join(outsideDir, "secret.md")
	writeFile(t, outsideFile, "outside secret")

	root := filepath.Join(base, "factory")
	writeFile(t, filepath.Join(root, "software-factory.yaml"), fmt.Sprintf(minimalFactoryYAML, "link.md"))
	writeFile(t, filepath.Join(root, "agents", "lead", "agent.md"), "---\nrole: lead\n---\nBody.\n")
	if err := os.Symlink(outsideFile, filepath.Join(root, "link.md")); err != nil {
		t.Fatalf("Symlink: %v", err)
	}

	factory, errs, unsupported, err := Load(root, t.TempDir())
	if err == nil && len(errs) == 0 && len(unsupported) == 0 {
		t.Fatalf("Load: want a prompt file symlink escaping the CSFS root to be rejected, got factory=%+v", factory)
	}
}

func TestLoad_LeadAgentNameTraversal_Rejected(t *testing.T) {
	base := t.TempDir()
	writeFile(t, filepath.Join(base, "outside", "agent.md"), "---\nrole: lead\n---\nBody.\n")

	root := filepath.Join(base, "factory")
	writeFile(t, filepath.Join(root, "software-factory.yaml"), `csfsVersion: "0.1"
name: test-factory
repositories:
  - owner: acme
    name: repo
agentDefaults:
  model: claude-sonnet-4-6
pipeline:
  agent: ../../outside
  start:
    to: work
  stages:
    work:
      agent: lead
      prompt: Do the work.
      to: end
`)

	_, errs, unsupported, err := Load(root, t.TempDir())
	if err == nil {
		t.Fatalf("Load: want error for a lead agent name escaping the CSFS root, got errs=%v unsupported=%v", errs, unsupported)
	}
}

func TestResolveAgent_HarnessOverrideWithNoTypeFallsBackToDefaultModel(t *testing.T) {
	defaults, err := parseYAMLDocument([]byte("model: claude-sonnet-4-6\n"))
	if err != nil {
		t.Fatalf("parseYAMLDocument defaults: %v", err)
	}
	override, err := parseYAMLDocument([]byte("role: lead\nharness:\n  reasoningLevel: high\n"))
	if err != nil {
		t.Fatalf("parseYAMLDocument override: %v", err)
	}

	agent := resolveAgent(defaults, override)

	if agent.Model != "claude-sonnet-4-6" {
		t.Errorf("Model = %q, want %q: a harness override with no type and no default harness to borrow one from cannot stand on its own", agent.Model, "claude-sonnet-4-6")
	}
	if !reflect.DeepEqual(agent.Harness, Harness{}) {
		t.Errorf("Harness = %+v, want zero value", agent.Harness)
	}
}

func TestLoad_XKeysSurviveAtRootAndNestedObject(t *testing.T) {
	dir := filepath.Join("testdata", "valid", "x-keys")

	factory, errs, unsupported, err := Load(dir, t.TempDir())
	if err != nil {
		t.Fatalf("Load: unexpected error %v", err)
	}
	if len(errs) != 0 {
		t.Fatalf("Load errs = %v, want empty", errs)
	}
	if len(unsupported) != 0 {
		t.Fatalf("Load unsupported = %v, want empty", unsupported)
	}

	if got := factory.X["x-acme"]; got != "root-value" {
		t.Errorf("Factory.X[x-acme] = %v, want %q", got, "root-value")
	}
	if len(factory.Pipeline.Stages) != 1 {
		t.Fatalf("Stages = %v, want exactly one", factory.Pipeline.Stages)
	}
	if got := factory.Pipeline.Stages[0].X["x-acme"]; got != "stage-value" {
		t.Errorf("Stages[0].X[x-acme] = %v, want %q", got, "stage-value")
	}

	golden, err := os.ReadFile(filepath.Join(dir, "golden.json")) //nolint:gosec // dir is a fixed testdata path, not external input
	if err != nil {
		t.Fatalf("ReadFile golden: %v", err)
	}
	var want Factory
	if err := json.Unmarshal(golden, &want); err != nil {
		t.Fatalf("Unmarshal golden: %v", err)
	}

	gotJSON, err := json.MarshalIndent(factory, "", "  ")
	if err != nil {
		t.Fatalf("Marshal factory: %v", err)
	}
	wantJSON, err := json.MarshalIndent(want, "", "  ")
	if err != nil {
		t.Fatalf("Marshal want: %v", err)
	}
	if !bytes.Equal(gotJSON, wantJSON) {
		t.Errorf("factory JSON mismatch:\ngot:  %s\nwant: %s", gotJSON, wantJSON)
	}
}

func TestLoad_CheckCommandForm(t *testing.T) {
	for _, tc := range []struct {
		name     string
		value    string
		want     []string
		isString bool
	}{
		{"scalar", "command: echo hello", []string{"echo hello"}, true},
		{"argv", "command: [echo, hello]", []string{"echo", "hello"}, false},
		{"single argv", "command: [echo]", []string{"echo"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var doc yaml.Node
			if err := yaml.Unmarshal([]byte(tc.value), &doc); err != nil {
				t.Fatal(err)
			}
			got := mapCheck("check", doc.Content[0])
			if !reflect.DeepEqual(got.Command, tc.want) || got.CommandIsString != tc.isString {
				t.Fatalf("command = %q, isString = %t; want %q, %t", got.Command, got.CommandIsString, tc.want, tc.isString)
			}
		})
	}
}
