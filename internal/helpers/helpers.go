package helpers

import (
	"encoding/json"
	"fmt"
	"strings"

	"go.yaml.in/yaml/v3"
)

// PointerOr returns *p when p is non-nil, and def otherwise.
func PointerOr[T any](p *T, def T) T {
	if p != nil {
		return *p
	}
	return def
}

// ToString converts a values.Value-like interface{} to its string representation.
func ToString(v any) string {
	switch val := v.(type) {
	case string:
		return val
	case bool:
		return fmt.Sprintf("%t", val)
	case int:
		return fmt.Sprintf("%d", val)
	case int64:
		return fmt.Sprintf("%d", val)
	case float64:
		// Check if it's actually an integer value
		if val == float64(int64(val)) {
			return fmt.Sprintf("%d", int64(val))
		}
		return fmt.Sprintf("%g", val)
	case json.Number:
		return string(val)
	case *yaml.Node:
		return YamlNodeToString(val)
	default:
		return fmt.Sprintf("%v", val)
	}
}

// YamlNodeToString converts a YAML node to its string representation.
// Scalar nodes (strings, numbers, bools) yield their literal value;
// composite nodes (maps, sequences) are re-serialized as YAML.
func YamlNodeToString(node *yaml.Node) string {
	if node == nil {
		return ""
	}
	if node.Kind == yaml.ScalarNode {
		return node.Value
	}
	out, err := yaml.Marshal(node)
	if err != nil {
		return fmt.Sprintf("%v", node)
	}
	return strings.TrimRight(string(out), "\n")
}
