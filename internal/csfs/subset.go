package csfs

import (
	"os"
	"path/filepath"

	yaml "go.yaml.in/yaml/v3"
)

// SubsetItem is one named CSFS construct the MVP either supports or
// rejects.
type SubsetItem struct {
	Name      string
	Supported bool
	// Field is the dotted/slash path fragment printed in an
	// "unsupported: <file>: <field>" line when this item's Supported is
	// false and the rejection walk finds it. Empty for supported items.
	Field string
}

// SupportedSubset is the single table onrise validate --supported prints
// and the subset-rejection walk reads from.
var SupportedSubset = []SubsetItem{
	{Name: "linear bare-string `to` pipeline", Supported: true},
	{Name: "Claude Code / Codex agents (model or harness)", Supported: true},
	{Name: "stage prompt files", Supported: true},
	{Name: "approval gates without `when`", Supported: true},
	{Name: "check gates", Supported: true},
	{Name: "holdout bound to ONRISE_HOME scenarios, cases with command", Supported: true},
	{Name: "GitHub triggers (P2-05 source/events)", Supported: true},
	{Name: "x- keys", Supported: true},

	{Name: "compound stages", Supported: false, Field: "stages/<name>/stages"},
	{Name: "import", Supported: false, Field: "import"},
	{Name: "agentFrom", Supported: false, Field: "stages/<name>/agentFrom"},
	{Name: "conditional to edges", Supported: false, Field: "stages/<name>/to"},
	{Name: "fan-out edges", Supported: false, Field: "stages/<name>/to"},
	{Name: "join edges", Supported: false, Field: "stages/<name>/to"},
	{Name: "external-event edges", Supported: false, Field: "stages/<name>/to"},
	{Name: "closesOn", Supported: false, Field: "pipeline/closesOn"},
	{Name: "approval gates with when", Supported: false, Field: "stages/<name>/approvals/<name>/when"},
	{Name: "environments/", Supported: false, Field: "environments"},
	{Name: "webhooks/", Supported: false, Field: "webhooks"},
	{Name: "evaluators/", Supported: false, Field: "evaluators"},
	{Name: "trials/", Supported: false, Field: "trials"},
	{Name: "policyHooks", Supported: false, Field: "policyHooks"},
	{Name: "mcpServers", Supported: false, Field: "mcpServers"},
	{Name: "secrets", Supported: false, Field: "secrets"},
	{Name: "networkPolicy", Supported: false, Field: "networkPolicy"},
	{Name: "holdout cases without command", Supported: false, Field: "scenarios/<suite>/cases/<case>/command"},
	{Name: "in-repo scenarios/ directory", Supported: false, Field: "scenarios"},
}

// fieldFor returns SupportedSubset's Field for the rejected item named
// name, so the rejection walk below reads the same table --supported
// prints instead of keeping a second copy of each Field string.
func fieldFor(name string) string {
	for _, item := range SupportedSubset {
		if item.Name == name {
			return item.Field
		}
	}
	return ""
}

const rootDocFile = "software-factory.yaml"

// unsupportedIn walks the decoded software-factory.yaml document (doc)
// and the directories directly under root, collecting one
// UnsupportedError per construct outside SupportedSubset found, in
// document order.
func unsupportedIn(root string, doc *yaml.Node) []UnsupportedError {
	var out []UnsupportedError

	if mappingChild(doc, "secrets") != nil {
		out = append(out, UnsupportedError{File: rootDocFile, Field: fieldFor("secrets")})
	}
	if mappingChild(doc, "mcpServers") != nil {
		out = append(out, UnsupportedError{File: rootDocFile, Field: fieldFor("mcpServers")})
	}
	if mappingChild(doc, "policyHooks") != nil {
		out = append(out, UnsupportedError{File: rootDocFile, Field: fieldFor("policyHooks")})
	}
	if mappingChild(doc, "networkPolicy") != nil {
		out = append(out, UnsupportedError{File: rootDocFile, Field: fieldFor("networkPolicy")})
	}

	if defaults := mappingChild(doc, "agentDefaults"); defaults != nil {
		if mappingChild(defaults, "secrets") != nil {
			out = append(out, UnsupportedError{File: rootDocFile, Field: fieldFor("secrets")})
		}
		if mappingChild(defaults, "mcpServers") != nil {
			out = append(out, UnsupportedError{File: rootDocFile, Field: fieldFor("mcpServers")})
		}
		if mappingChild(defaults, "policyHooks") != nil {
			out = append(out, UnsupportedError{File: rootDocFile, Field: fieldFor("policyHooks")})
		}
	}

	if pipeline := mappingChild(doc, "pipeline"); pipeline != nil {
		out = append(out, unsupportedInPipeline(pipeline)...)
	}

	out = append(out, unsupportedDirs(root)...)

	return out
}

func unsupportedInPipeline(pipeline *yaml.Node) []UnsupportedError {
	var out []UnsupportedError

	if mappingChild(pipeline, "import") != nil {
		out = append(out, UnsupportedError{File: rootDocFile, Field: fieldFor("import")})
	}
	if mappingChild(pipeline, "closesOn") != nil {
		out = append(out, UnsupportedError{File: rootDocFile, Field: fieldFor("closesOn")})
	}

	stages := mappingChild(pipeline, "stages")
	for _, name := range mappingKeys(stages) {
		out = append(out, unsupportedInStage(name, mappingChild(stages, name))...)
	}

	return out
}

func unsupportedInStage(name string, stage *yaml.Node) []UnsupportedError {
	var out []UnsupportedError

	if mappingChild(stage, "stages") != nil {
		out = append(out, UnsupportedError{File: rootDocFile, Field: "stages/" + name + "/stages"})
	}
	if mappingChild(stage, "import") != nil {
		out = append(out, UnsupportedError{File: rootDocFile, Field: fieldFor("import")})
	}
	if mappingChild(stage, "agentFrom") != nil {
		out = append(out, UnsupportedError{File: rootDocFile, Field: "stages/" + name + "/agentFrom"})
	}
	if to := mappingChild(stage, "to"); to != nil && !isScalarString(to) {
		out = append(out, UnsupportedError{File: rootDocFile, Field: "stages/" + name + "/to"})
	}

	approvals := mappingChild(stage, "approvals")
	for _, gateName := range mappingKeys(approvals) {
		gate := mappingChild(approvals, gateName)
		if mappingChild(gate, "when") != nil {
			out = append(out, UnsupportedError{
				File:  rootDocFile,
				Field: "stages/" + name + "/approvals/" + gateName + "/when",
			})
		}
	}

	return out
}

// unsupportedDirs reports the MVP-unsupported resource directories
// (environments/, webhooks/, evaluators/, trials/) when present directly
// under root.
func unsupportedDirs(root string) []UnsupportedError {
	var out []UnsupportedError
	for _, dir := range []string{"environments", "webhooks", "evaluators", "trials"} {
		info, err := os.Stat(filepath.Join(root, dir))
		if err == nil && info.IsDir() {
			out = append(out, UnsupportedError{File: dir, Field: fieldFor(dir + "/")})
		}
	}
	return out
}
