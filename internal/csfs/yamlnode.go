package csfs

import (
	"strings"

	yaml "go.yaml.in/yaml/v3"
)

// parseYAMLDocument decodes a YAML document into its root mapping node.
// Reading back through *yaml.Node, rather than decoding straight into a
// Go map, is what lets later code recover declaration order (criterion 5
// needs approvals and checks in the order they were written, which a Go
// map cannot preserve).
func parseYAMLDocument(data []byte) (*yaml.Node, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	if len(doc.Content) == 0 {
		return nil, nil
	}
	return doc.Content[0], nil
}

// mappingChild returns the value node for key in mapping node n, or nil
// if n is not a mapping or has no such key.
func mappingChild(n *yaml.Node, key string) *yaml.Node {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}

// mappingKeys returns a mapping node's keys in declaration order.
func mappingKeys(n *yaml.Node) []string {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	keys := make([]string, 0, len(n.Content)/2)
	for i := 0; i+1 < len(n.Content); i += 2 {
		keys = append(keys, n.Content[i].Value)
	}
	return keys
}

// isScalarString reports whether n is a plain scalar, which is how a
// bare-string `to` edge is told apart from the unsupported object/array
// forms.
func isScalarString(n *yaml.Node) bool {
	return n != nil && n.Kind == yaml.ScalarNode
}

// isExplicitNull reports whether n is an explicit YAML null (`null` or
// `~`), as opposed to the key being absent. Inheritance (SPEC.md 3.1)
// treats these two cases differently for harness.reasoningLevel and
// harness.auth.
func isExplicitNull(n *yaml.Node) bool {
	return n != nil && n.Tag == "!!null"
}

// isYAMLString reports whether n resolved to the YAML string type
// (tag !!str), unlike isScalarString, which only tells a scalar apart
// from a mapping or sequence and so also accepts an int, bool, float
// or null scalar that merely looks like one. A quoted scalar always
// resolves to !!str regardless of its content; a plain scalar does
// not when it reads as another type.
func isYAMLString(n *yaml.Node) bool {
	return n != nil && n.Kind == yaml.ScalarNode && n.Tag == "!!str"
}

// hasNonWhitespace reports whether s contains at least one character
// that is not whitespace, matching the \S the CSFS case schema's
// nonEmptyString pattern requires of command.
func hasNonWhitespace(s string) bool {
	return strings.TrimSpace(s) != ""
}

// decodeString returns n's scalar value, or "" if n is nil or not a
// scalar.
func decodeString(n *yaml.Node) string {
	if n == nil || n.Kind != yaml.ScalarNode {
		return ""
	}
	return n.Value
}

// xValues returns the "x-" prefixed keys directly under n, decoded to Go
// values, for criterion 6's x- key preservation.
func xValues(n *yaml.Node) map[string]any {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	var out map[string]any
	for i := 0; i+1 < len(n.Content); i += 2 {
		key := n.Content[i].Value
		if !strings.HasPrefix(key, "x-") {
			continue
		}
		if out == nil {
			out = map[string]any{}
		}
		var v any
		if err := n.Content[i+1].Decode(&v); err == nil {
			out[key] = v
		}
	}
	return out
}
