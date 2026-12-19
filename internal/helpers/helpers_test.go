package helpers

import (
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestToStringYamlNode(t *testing.T) {
	tests := []struct {
		name     string
		input    string // YAML source for the node
		expected string
	}{
		{"plain scalar", "fiction", "fiction"},
		{"quoted scalar", `"8"`, "8"},
		{"integer scalar", "42", "42"},
		{"bool scalar", "true", "true"},
		{"empty scalar", `""`, ""},
		{"mapping node", "{a: 1, b: two}", "{a: 1, b: two}"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var node yaml.Node
			if err := yaml.Unmarshal([]byte(tt.input), &node); err != nil {
				t.Fatalf("failed to parse test YAML: %v", err)
			}

			// Unmarshal wraps content in a document node; dig into it.
			got := ToString(&node)
			if node.Kind == yaml.DocumentNode && len(node.Content) > 0 {
				got = ToString(node.Content[0])
			}
			if strings.TrimSpace(got) != strings.TrimSpace(tt.expected) {
				t.Errorf("ToString(yaml node) = %q, want %q", got, tt.expected)
			}
		})
	}
}

func TestToStringYamlNodeNil(t *testing.T) {
	var node *yaml.Node
	if got := ToString(node); got != "" {
		t.Errorf("ToString(nil node) = %q, want %q", got, "")
	}
}
