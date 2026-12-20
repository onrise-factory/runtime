package csfs

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/onrise-factory/runtime/internal/events"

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
	{Name: "agents with harness.type claude-code or codex, or bare model prefix claude-, gpt-, or codex-", Supported: true},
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

// isRejected reports whether SupportedSubset marks the item named name
// as unsupported. Every detector below gates on this instead of
// hardcoding which constructs are rejected, so SupportedSubset is the
// single table driving both --supported and the rejection walk:
// flipping an entry's Supported here changes what the walk rejects.
func isRejected(name string) bool {
	for _, item := range SupportedSubset {
		if item.Name == name {
			return !item.Supported
		}
	}
	return false
}

const rootDocFile = "software-factory.yaml"

// unsupportedIn walks the decoded software-factory.yaml document (doc)
// and the directories directly under root, collecting one
// UnsupportedError per construct outside SupportedSubset found, in
// document order.
func unsupportedIn(root string, doc *yaml.Node) []UnsupportedError {
	var out []UnsupportedError

	if isRejected("secrets") && mappingChild(doc, "secrets") != nil {
		out = append(out, UnsupportedError{File: rootDocFile, Field: fieldFor("secrets")})
	}
	if isRejected("mcpServers") && mappingChild(doc, "mcpServers") != nil {
		out = append(out, UnsupportedError{File: rootDocFile, Field: fieldFor("mcpServers")})
	}
	if isRejected("policyHooks") && mappingChild(doc, "policyHooks") != nil {
		out = append(out, UnsupportedError{File: rootDocFile, Field: fieldFor("policyHooks")})
	}
	if isRejected("networkPolicy") && mappingChild(doc, "networkPolicy") != nil {
		out = append(out, UnsupportedError{File: rootDocFile, Field: fieldFor("networkPolicy")})
	}

	if defaults := mappingChild(doc, "agentDefaults"); defaults != nil {
		out = append(out, unsupportedAgentValues(defaults, rootDocFile)...)
		if isRejected("secrets") && mappingChild(defaults, "secrets") != nil {
			out = append(out, UnsupportedError{File: rootDocFile, Field: fieldFor("secrets")})
		}
		if isRejected("mcpServers") && mappingChild(defaults, "mcpServers") != nil {
			out = append(out, UnsupportedError{File: rootDocFile, Field: fieldFor("mcpServers")})
		}
		if isRejected("policyHooks") && mappingChild(defaults, "policyHooks") != nil {
			out = append(out, UnsupportedError{File: rootDocFile, Field: fieldFor("policyHooks")})
		}
	}

	if pipeline := mappingChild(doc, "pipeline"); pipeline != nil {
		out = append(out, unsupportedInPipeline(pipeline)...)
	}

	out = append(out, unsupportedInAgents(root)...)
	out = append(out, unsupportedInTriggers(root)...)
	out = append(out, unsupportedDirs(root)...)

	return out
}

func unsupportedInTriggers(root string) []UnsupportedError {
	entries, err := os.ReadDir(filepath.Join(root, "triggers"))
	if err != nil {
		return nil
	}
	var out []UnsupportedError
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		rel := filepath.Join("triggers", entry.Name(), "trigger.md")
		data, err := os.ReadFile(filepath.Join(root, rel)) //nolint:gosec // entry comes from root's directory
		if err != nil {
			continue
		}
		front, ok := splitFrontMatter(data)
		if !ok {
			continue
		}
		node, err := parseYAMLDocument(front)
		if err != nil {
			continue
		}
		on := mappingChild(node, "on")
		if on == nil {
			continue
		}
		for _, item := range on.Content {
			source, event := decodeString(mappingChild(item, "source")), decodeString(mappingChild(item, "event"))
			if !events.Supported(source, event) {
				out = append(out, UnsupportedError{File: rel, Field: "on: source=" + source + " event=" + event})
			}
		}
	}
	return out
}

// agentFrontmatterFields are the agent-level fields that are rejected
// everywhere else in the tree (SupportedSubset key == the frontmatter
// key, for every one of these) but which a per-agent agents/<name>/
// agent.md can also set, bypassing the root/agentDefaults-only checks
// above.
var agentFrontmatterFields = []string{"import", "secrets", "mcpServers", "policyHooks", "networkPolicy"}

// unsupportedInAgents walks every agents/<name>/agent.md directly under
// root (not just the pipeline's lead agent) and reports any rejected
// field found in its frontmatter.
func unsupportedInAgents(root string) []UnsupportedError {
	entries, err := os.ReadDir(filepath.Join(root, "agents"))
	if err != nil {
		return nil
	}

	var out []UnsupportedError
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}

		rel := "agents/" + entry.Name() + "/agent.md"
		data, err := os.ReadFile(filepath.Join(root, rel)) //nolint:gosec // rel is one of root's own directory entries, not external input
		if err != nil {
			continue
		}
		front, ok := splitFrontMatter(data)
		if !ok {
			continue
		}
		node, err := parseYAMLDocument(front)
		if err != nil || node == nil {
			continue
		}

		for _, field := range agentFrontmatterFields {
			if isRejected(field) && mappingChild(node, field) != nil {
				out = append(out, UnsupportedError{File: rel, Field: fieldFor(field)})
			}
		}
		out = append(out, unsupportedAgentValues(node, rel)...)
	}
	return out
}

func unsupportedAgentValues(node *yaml.Node, file string) []UnsupportedError {
	var out []UnsupportedError
	if kind := mappingChild(mappingChild(node, "harness"), "type"); kind != nil {
		value := decodeString(kind)
		if value != "claude-code" && value != "codex" {
			out = append(out, UnsupportedError{File: file, Field: "harness.type: " + value})
		}
	}
	if model := mappingChild(node, "model"); model != nil {
		value := decodeString(model)
		if !strings.HasPrefix(value, "claude-") && !strings.HasPrefix(value, "gpt-") && !strings.HasPrefix(value, "codex-") {
			out = append(out, UnsupportedError{File: file, Field: "model: " + value})
		}
	}
	return out
}

func unsupportedInPipeline(pipeline *yaml.Node) []UnsupportedError {
	var out []UnsupportedError

	if isRejected("import") && mappingChild(pipeline, "import") != nil {
		out = append(out, UnsupportedError{File: rootDocFile, Field: fieldFor("import")})
	}
	if isRejected("closesOn") && mappingChild(pipeline, "closesOn") != nil {
		out = append(out, UnsupportedError{File: rootDocFile, Field: fieldFor("closesOn")})
	}

	out = append(out, unsupportedToEdge(mappingChild(mappingChild(pipeline, "start"), "to"), "pipeline/start/to")...)

	stages := mappingChild(pipeline, "stages")
	for _, name := range mappingKeys(stages) {
		out = append(out, unsupportedInStage(name, mappingChild(stages, name))...)
	}

	return out
}

func unsupportedInStage(name string, stage *yaml.Node) []UnsupportedError {
	var out []UnsupportedError

	if isRejected("compound stages") && mappingChild(stage, "stages") != nil {
		out = append(out, UnsupportedError{File: rootDocFile, Field: "stages/" + name + "/stages"})
	}
	if isRejected("import") && mappingChild(stage, "import") != nil {
		out = append(out, UnsupportedError{File: rootDocFile, Field: fieldFor("import")})
	}
	if isRejected("agentFrom") && mappingChild(stage, "agentFrom") != nil {
		out = append(out, UnsupportedError{File: rootDocFile, Field: "stages/" + name + "/agentFrom"})
	}
	out = append(out, unsupportedToEdge(mappingChild(stage, "to"), "stages/"+name+"/to")...)

	approvals := mappingChild(stage, "approvals")
	for _, gateName := range mappingKeys(approvals) {
		gate := mappingChild(approvals, gateName)
		if isRejected("approval gates with when") && mappingChild(gate, "when") != nil {
			out = append(out, UnsupportedError{
				File:  rootDocFile,
				Field: "stages/" + name + "/approvals/" + gateName + "/when",
			})
		}
	}

	return out
}

// edgeCategories maps each of the four non-bare-string `to` edge forms
// to the SupportedSubset item that governs it and the edgeTarget key
// that identifies it, so a `to` edge's category decides which single
// table entry gates its rejection instead of one blanket check for
// every non-scalar form.
var edgeCategories = []struct {
	tableName string
	key       string
}{
	{"fan-out edges", "stages"},
	{"join edges", "join"},
	{"external-event edges", "on"},
	{"conditional to edges", "when"},
}

// unsupportedToEdge reports one UnsupportedError per category present
// in to (a stage's or the pipeline start's `to`) whose matching
// SupportedSubset entry is still rejected. A single edge can belong to
// more than one category at once (e.g. a fan-out branch that also
// carries `when`), so every item is checked against every category
// independently instead of stopping at the first match: an edge is
// accepted only when every category it belongs to is supported.
func unsupportedToEdge(to *yaml.Node, field string) []UnsupportedError {
	if to == nil || isScalarString(to) {
		return nil
	}
	if to.Kind != yaml.SequenceNode {
		return []UnsupportedError{{File: rootDocFile, Field: field}}
	}

	matched := false
	var out []UnsupportedError
	for _, cat := range edgeCategories {
		present := false
		for _, item := range to.Content {
			if mappingChild(item, cat.key) != nil {
				present = true
				break
			}
		}
		if !present {
			continue
		}
		matched = true
		if isRejected(cat.tableName) {
			out = append(out, UnsupportedError{File: rootDocFile, Field: field})
		}
	}
	if !matched {
		// An array form present but none of the four known edge
		// categories: an unrecognized shape, rejected regardless.
		return []UnsupportedError{{File: rootDocFile, Field: field}}
	}
	return out
}

// unsupportedDirs reports the MVP-unsupported resource directories
// (environments/, webhooks/, evaluators/, trials/) when present directly
// under root.
func unsupportedDirs(root string) []UnsupportedError {
	var out []UnsupportedError
	for _, dir := range []string{"environments", "webhooks", "evaluators", "trials"} {
		if !isRejected(dir + "/") {
			continue
		}
		info, err := os.Stat(filepath.Join(root, dir))
		if err == nil && info.IsDir() {
			out = append(out, UnsupportedError{File: dir, Field: fieldFor(dir + "/")})
		}
	}
	return out
}
