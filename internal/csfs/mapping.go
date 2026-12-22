package csfs

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	yaml "go.yaml.in/yaml/v3"
)

// safeJoin resolves rel against root and returns the result only if it
// stays inside root, both lexically (rejecting a "../" escape before
// touching the filesystem) and after resolving symlinks (rejecting one
// that points outside root). rel comes from the CSFS tree's own YAML
// content (a stage's prompt.file, or the pipeline's agent name used to
// build an agents/<name>/agent.md path) and is not otherwise
// constrained by the schema, so it must never be trusted outright.
func safeJoin(root, rel string) (string, error) {
	if filepath.IsAbs(rel) {
		return "", fmt.Errorf("%s: must be a relative path", rel)
	}

	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	joined := filepath.Join(absRoot, rel)

	if joined != absRoot && !strings.HasPrefix(joined, absRoot+string(filepath.Separator)) {
		return "", fmt.Errorf("%s: resolves outside the CSFS root", rel)
	}

	resolvedRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(joined)
	if err != nil {
		if os.IsNotExist(err) {
			return joined, nil
		}
		return "", err
	}
	if resolved != resolvedRoot && !strings.HasPrefix(resolved, resolvedRoot+string(filepath.Separator)) {
		return "", fmt.Errorf("%s: resolves outside the CSFS root via a symlink", rel)
	}

	return resolved, nil
}

// mapFactory maps an in-subset, CSFS-valid document rooted at root into a
// Factory.
func mapFactory(root string, doc *yaml.Node) (Factory, error) {
	pipelineNode := mappingChild(doc, "pipeline")

	pipeline, err := mapPipeline(root, doc, pipelineNode)
	if err != nil {
		return Factory{}, err
	}

	return Factory{
		Name:        decodeString(mappingChild(doc, "name")),
		CSFSVersion: decodeString(mappingChild(doc, "csfsVersion")),
		Pipeline:    pipeline,
		X:           xValues(doc),
	}, nil
}

func mapPipeline(root string, doc, pipelineNode *yaml.Node) (Pipeline, error) {
	if pipelineNode == nil {
		return Pipeline{}, nil
	}

	leadAgent, err := resolveLeadAgent(root, doc, pipelineNode)
	if err != nil {
		return Pipeline{}, err
	}

	stages, err := mapStagesInPathOrder(root, pipelineNode)
	if err != nil {
		return Pipeline{}, err
	}

	return Pipeline{
		LeadAgent: leadAgent,
		Stages:    stages,
		X:         xValues(pipelineNode),
	}, nil
}

// mapStagesInPathOrder walks the single start-to-end chain (only
// bare-string `to` edges are in-subset, so the chain never branches) and
// maps each stage in visit order.
func mapStagesInPathOrder(root string, pipelineNode *yaml.Node) ([]Stage, error) {
	stagesNode := mappingChild(pipelineNode, "stages")
	cur := decodeString(mappingChild(mappingChild(pipelineNode, "start"), "to"))

	var stages []Stage
	visited := map[string]bool{}
	for cur != "" && cur != "end" && !visited[cur] {
		visited[cur] = true
		stageNode := mappingChild(stagesNode, cur)
		stage, err := mapStage(root, cur, stageNode)
		if err != nil {
			return nil, err
		}
		stages = append(stages, stage)
		cur = decodeString(mappingChild(stageNode, "to"))
	}
	return stages, nil
}

func mapStage(root, name string, n *yaml.Node) (Stage, error) {
	prompt, err := mapPrompt(root, mappingChild(n, "prompt"))
	if err != nil {
		return Stage{}, err
	}

	stage := Stage{
		Name:   name,
		Agent:  decodeString(mappingChild(n, "agent")),
		Prompt: prompt,
		X:      xValues(n),
	}

	approvals := mappingChild(n, "approvals")
	for _, gateName := range mappingKeys(approvals) {
		stage.Approvals = append(stage.Approvals, mapApproval(gateName, mappingChild(approvals, gateName)))
	}

	checks := mappingChild(n, "checks")
	for _, checkName := range mappingKeys(checks) {
		stage.Checks = append(stage.Checks, mapCheck(checkName, mappingChild(checks, checkName)))
	}

	if holdoutNode := mappingChild(n, "holdout"); holdoutNode != nil {
		holdout := mapHoldout(holdoutNode)
		stage.Holdout = &holdout
	}

	return stage, nil
}

// mapPrompt resolves a stage's prompt, either inline text or a
// {file: <path>} reference relative to the tree root.
func mapPrompt(root string, n *yaml.Node) (string, error) {
	if n == nil {
		return "", nil
	}
	if isScalarString(n) {
		return n.Value, nil
	}
	if file := mappingChild(n, "file"); file != nil {
		path, err := safeJoin(root, decodeString(file))
		if err != nil {
			return "", err
		}
		data, err := os.ReadFile(path) //nolint:gosec // path is checked by safeJoin to stay inside the CSFS root
		if err != nil {
			return "", err
		}
		return string(data), nil
	}
	return "", nil
}

func mapApproval(name string, n *yaml.Node) Approval {
	a := Approval{
		Name:              name,
		Kind:              decodeString(mappingChild(n, "kind")),
		Prompt:            decodeString(mappingChild(n, "prompt")),
		Outputs:           decodeString(mappingChild(n, "outputs")),
		RequiredApprovers: 1,
		X:                 xValues(n),
	}
	if ra := mappingChild(n, "requiredApprovers"); ra != nil {
		var v int
		if err := ra.Decode(&v); err == nil {
			a.RequiredApprovers = v
		}
	}
	return a
}

func mapCheck(name string, n *yaml.Node) Check {
	c := Check{
		Name:             name,
		WorkingDirectory: decodeString(mappingChild(n, "workingDirectory")),
		OnFailure:        "block",
		X:                xValues(n),
	}

	if cmd := mappingChild(n, "command"); cmd != nil {
		if isScalarString(cmd) {
			c.Command = []string{cmd.Value}
			c.CommandIsString = true
		} else {
			var argv []string
			if err := cmd.Decode(&argv); err == nil {
				c.Command = argv
			}
		}
	}
	if of := mappingChild(n, "onFailure"); of != nil {
		c.OnFailure = decodeString(of)
	}
	if ts := mappingChild(n, "timeoutSeconds"); ts != nil {
		_ = ts.Decode(&c.TimeoutSeconds)
	}
	if retries := mappingChild(n, "retries"); retries != nil {
		if max := mappingChild(retries, "max"); max != nil {
			_ = max.Decode(&c.RetriesMax)
		}
		if backoff := mappingChild(retries, "backoffSeconds"); backoff != nil {
			_ = backoff.Decode(&c.RetriesBackoffSeconds)
		}
	}

	return c
}

func mapHoldout(n *yaml.Node) Holdout {
	h := Holdout{
		Suite: decodeString(mappingChild(n, "suite")),
		X:     xValues(n),
	}
	if ms := mappingChild(n, "minSatisfaction"); ms != nil {
		if err := ms.Decode(&h.MinSatisfaction); err == nil {
			h.HasMinSatisfaction = true
		}
	}
	return h
}

// resolveLeadAgent resolves the pipeline's lead agent (pipeline.agent)
// through the agentDefaults -> agents/<name>/agent.md inheritance chain
// (SPEC.md 3.1).
func resolveLeadAgent(root string, doc, pipelineNode *yaml.Node) (Agent, error) {
	name := decodeString(mappingChild(pipelineNode, "agent"))
	defaults := mappingChild(doc, "agentDefaults")

	agentPath, err := safeJoin(root, filepath.Join("agents", name, "agent.md"))
	if err != nil {
		return Agent{}, err
	}
	data, err := os.ReadFile(agentPath) //nolint:gosec // path is checked by safeJoin to stay inside the CSFS root
	if err != nil {
		return Agent{}, err
	}

	front, ok := splitFrontMatter(data)
	if !ok {
		return Agent{}, fmt.Errorf("%s: missing frontmatter fence", agentPath)
	}
	override, err := parseYAMLDocument(front)
	if err != nil {
		return Agent{}, err
	}

	agent := resolveAgent(defaults, override)
	agent.Name = name
	return agent, nil
}

// resolveAgent resolves one agent's model/harness against its defaults
// (SPEC.md 3.1). An agent-level model or harness (set to a non-null
// value) replaces the default's choice outright, since the two are
// mutually exclusive at each level; otherwise the agent inherits
// whichever the default used.
func resolveAgent(defaults, override *yaml.Node) Agent {
	a := Agent{
		Role: decodeString(mappingChild(override, "role")),
		X:    xValues(override),
	}

	overrideModel := mappingChild(override, "model")
	overrideHarness := mappingChild(override, "harness")

	switch {
	case overrideHarness != nil && !isExplicitNull(overrideHarness):
		if merged := mergeHarness(mappingChild(defaults, "harness"), overrideHarness); merged.Type != "" {
			a.Harness = merged
		} else {
			// The override's harness has no type, and there is no
			// default harness to borrow one from (defaults used
			// model instead), so it cannot stand on its own: a
			// harness with no type is indistinguishable from
			// unset (SPEC.md 3.1). Fall back to the default's
			// model instead of returning a type-less harness.
			a.Model = decodeString(mappingChild(defaults, "model"))
		}
	case overrideModel != nil && !isExplicitNull(overrideModel):
		a.Model = decodeString(overrideModel)
	default:
		if defaultModel := mappingChild(defaults, "model"); defaultModel != nil {
			a.Model = decodeString(defaultModel)
		} else {
			a.Harness = mapHarness(mappingChild(defaults, "harness"))
		}
	}

	return a
}

// mapHarness maps a harness object wholesale, with no parent to merge
// against (used for a default harness, or an override that replaces the
// default outright).
func mapHarness(n *yaml.Node) Harness {
	return Harness{
		Type:           decodeString(mappingChild(n, "type")),
		Model:          decodeString(mappingChild(n, "model")),
		ReasoningLevel: decodeString(mappingChild(n, "reasoningLevel")),
		Auth:           decodeString(mappingChild(mappingChild(n, "auth"), "source")),
		X:              xValues(n),
	}
}

// mergeHarness merges override field-by-field onto defaultHarness
// (SPEC.md 3.4, read across to 3.1 for harness sub-fields): a field left
// out or set to null inherits the parent's value, except
// reasoningLevel and auth, where an explicit null wipes the inherited
// value instead of carrying it forward.
func mergeHarness(defaultHarness, override *yaml.Node) Harness {
	h := Harness{X: xValues(override)}

	if t := mappingChild(override, "type"); t != nil && !isExplicitNull(t) {
		h.Type = decodeString(t)
	} else {
		h.Type = decodeString(mappingChild(defaultHarness, "type"))
	}

	if m := mappingChild(override, "model"); m != nil && !isExplicitNull(m) {
		h.Model = decodeString(m)
	} else {
		h.Model = decodeString(mappingChild(defaultHarness, "model"))
	}

	if rl := mappingChild(override, "reasoningLevel"); rl != nil {
		if !isExplicitNull(rl) {
			h.ReasoningLevel = decodeString(rl)
		}
	} else {
		h.ReasoningLevel = decodeString(mappingChild(defaultHarness, "reasoningLevel"))
	}

	if auth := mappingChild(override, "auth"); auth != nil {
		if !isExplicitNull(auth) {
			h.Auth = decodeString(mappingChild(auth, "source"))
		}
	} else {
		h.Auth = decodeString(mappingChild(mappingChild(defaultHarness, "auth"), "source"))
	}

	return h
}

// splitFrontMatter returns the YAML bytes between a Markdown file's
// opening and closing "---" fences. The file is assumed to already be a
// well-formed, schema-validated frontmatter document (ValidateTree ran
// over it before mapping ever starts), so this only needs to handle that
// one shape.
func splitFrontMatter(data []byte) ([]byte, bool) {
	const fence = "---"
	if !bytes.HasPrefix(data, []byte(fence)) {
		return nil, false
	}
	rest := data[len(fence):]
	rest = bytes.TrimPrefix(rest, []byte("\r\n"))
	rest = bytes.TrimPrefix(rest, []byte("\n"))
	idx := bytes.Index(rest, []byte("\n"+fence))
	if idx < 0 {
		return nil, false
	}
	return rest[:idx], true
}
