package csfs

import (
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
