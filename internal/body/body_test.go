package body

import (
	"encoding/json"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestGenerateExampleBodyObjectTree(t *testing.T) {
	rb := &RequestBody{
		MediaType: "application/json",
		Schema: &BodySchema{
			TypeName: "object",
			Props: []BodyProp{
				{Name: "name", Schema: &BodySchema{TypeName: "string"}},
				{Name: "count", Schema: &BodySchema{TypeName: "integer"}},
				{Name: "enabled", Schema: &BodySchema{TypeName: "boolean"}},
				{Name: "status", Schema: &BodySchema{TypeName: "string", Enum: []string{"available", "sold"}}},
				{Name: "created", Schema: &BodySchema{TypeName: "string", Format: "date-time"}},
				{Name: "id", Schema: &BodySchema{TypeName: "string", Format: "uuid"}},
				{Name: "nested", Schema: &BodySchema{
					TypeName: "object",
					Props: []BodyProp{
						{Name: "inner", Schema: &BodySchema{TypeName: "string"}},
					},
				}},
				{Name: "tags", Schema: &BodySchema{
					TypeName: "array",
					Items:    &BodySchema{TypeName: "string"},
				}},
			},
		},
	}

	out := generateExampleBody(rb)
	if out == nil {
		t.Fatal("generateExampleBody returned nil")
	}

	var parsed map[string]any
	if err := json.Unmarshal(out, &parsed); err != nil {
		t.Fatalf("generated body is not valid JSON: %v (body: %s)", err, out)
	}

	want := map[string]any{
		"name":    "",
		"count":   float64(0),
		"enabled": false,
		"status":  "available",
		"created": "1970-01-01T00:00:00Z",
		"id":      "00000000-0000-0000-0000-000000000000",
		"nested":  map[string]any{"inner": ""},
		"tags":    []any{""},
	}
	for key, wantVal := range want {
		gotVal, ok := parsed[key]
		if !ok {
			t.Errorf("generated body missing key %q", key)
			continue
		}
		if !jsonEqual(gotVal, wantVal) {
			t.Errorf("key %q = %#v, want %#v", key, gotVal, wantVal)
		}
	}
}

func TestGenerateExampleBodyDefaultsAndComposition(t *testing.T) {
	t.Run("default value is used", func(t *testing.T) {
		rb := &RequestBody{
			MediaType: "application/json",
			Schema: &BodySchema{
				TypeName: "object",
				Props: []BodyProp{
					{Name: "level", Schema: &BodySchema{TypeName: "integer", Def: "42"}},
				},
			},
		}
		out := generateExampleBody(rb)
		if !strings.Contains(string(out), `"level": 42`) {
			t.Errorf("generated body should use the default value, got: %s", out)
		}
	})

	t.Run("allOf members are merged", func(t *testing.T) {
		// Simulate merging by building via BuildBodySchema would require the
		// library types; instead verify mergeProps directly.
		base := &BodySchema{TypeName: "object"}
		base.mergeProps(&BodySchema{Props: []BodyProp{{Name: "b"}}})
		base.mergeProps(&BodySchema{Props: []BodyProp{{Name: "b"}, {Name: "c"}}})
		if len(base.Props) != 2 {
			t.Errorf("mergeProps should deduplicate, got %d props", len(base.Props))
		}
	})

	t.Run("nil schema generates nothing", func(t *testing.T) {
		if out := generateExampleBody(&RequestBody{MediaType: "application/json"}); out != nil {
			t.Errorf("expected nil for a body without a schema, got %s", out)
		}
		if out := generateExampleBody(nil); out != nil {
			t.Errorf("expected nil for a nil body, got %s", out)
		}
	})
}

func TestGenerateExampleBodyYAMLMediaType(t *testing.T) {
	rb := &RequestBody{
		MediaType: "application/yaml",
		Schema: &BodySchema{
			TypeName: "object",
			Props: []BodyProp{
				{Name: "name", Schema: &BodySchema{TypeName: "string"}},
			},
		},
	}
	out := generateExampleBody(rb)
	if out == nil {
		t.Fatal("generateExampleBody returned nil")
	}
	// Output should be YAML, not JSON.
	if strings.Contains(string(out), "{") {
		t.Errorf("expected YAML output, got: %s", out)
	}
	if !strings.Contains(string(out), "name:") {
		t.Errorf("expected YAML mapping with name key, got: %s", out)
	}
}

func TestExampleBodyPrefersSpecExample(t *testing.T) {
	rb := &RequestBody{
		MediaType: "application/json",
		Schema:    &BodySchema{TypeName: "object", Props: []BodyProp{{Name: "x"}}},
		Example:   []byte(`{"from":"spec"}`),
	}
	if got := string(ExampleBody(rb)); got != `{"from":"spec"}` {
		t.Errorf("ExampleBody = %q, want the spec example", got)
	}

	rb.Example = nil
	if got := string(ExampleBody(rb)); !strings.Contains(got, `"x"`) {
		t.Errorf("ExampleBody should fall back to the generated body, got %q", got)
	}
}

func TestPickMediaType(t *testing.T) {
	tests := []struct {
		name  string
		types []string
		want  string
	}{
		{name: "prefers application/json", types: []string{"text/plain", "application/json"}, want: "application/json"},
		{name: "falls back to +json suffix", types: []string{"text/plain", "application/merge-patch+json"}, want: "application/merge-patch+json"},
		{name: "falls back to first declared", types: []string{"application/xml", "text/plain"}, want: "application/xml"},
		{name: "empty list", types: nil, want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := PickMediaType(tt.types); got != tt.want {
				t.Errorf("PickMediaType(%v) = %q, want %q", tt.types, got, tt.want)
			}
		})
	}
}

func TestYamlNodeToBytes(t *testing.T) {
	t.Run("renders mapping as JSON", func(t *testing.T) {
		var node yaml.Node
		if err := yaml.Unmarshal([]byte("name: fido\ncount: 3\n"), &node); err != nil {
			t.Fatalf("unmarshal failed: %v", err)
		}
		// yaml.Unmarshal into a Node yields a document node; use Content[0].
		docNode := &node
		if node.Kind == yaml.DocumentNode && len(node.Content) == 1 {
			docNode = node.Content[0]
		}
		out := YamlNodeToBytes(docNode, "application/json")
		var parsed map[string]any
		if err := json.Unmarshal(out, &parsed); err != nil {
			t.Fatalf("rendered output is not valid JSON: %v (out: %s)", err, out)
		}
		if parsed["name"] != "fido" || parsed["count"] != float64(3) {
			t.Errorf("rendered output = %s", out)
		}
	})

	t.Run("nil node renders nothing", func(t *testing.T) {
		if out := YamlNodeToBytes(nil, "application/json"); out != nil {
			t.Errorf("expected nil, got %s", out)
		}
	})
}

func TestEditorCommand(t *testing.T) {
	t.Run("uses EDITOR when set", func(t *testing.T) {
		t.Setenv("EDITOR", "code --wait")
		got := editorCommand()
		want := []string{"code", "--wait"}
		if len(got) != len(want) {
			t.Fatalf("editorCommand() = %v, want %v", got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("editorCommand() = %v, want %v", got, want)
			}
		}
	})

	t.Run("falls back to vi when unset", func(t *testing.T) {
		t.Setenv("EDITOR", "")
		if got := editorCommand(); len(got) != 1 || got[0] != "vi" {
			t.Errorf("editorCommand() = %v, want [vi]", got)
		}
	})
}

func TestSupportedBodyMediaType(t *testing.T) {
	tests := []struct {
		mt   string
		want bool
	}{
		{mt: "application/json", want: true},
		{mt: "application/json; charset=utf-8", want: true},
		{mt: "APPLICATION/JSON", want: true},
		{mt: "application/geo+json", want: true},
		{mt: "application/yaml", want: true},
		{mt: "text/yaml", want: true},
		{mt: "application/x-yaml", want: true},
		{mt: "text/x-yml", want: true},
		{mt: "application/xml", want: false},
		{mt: "text/plain", want: false},
		{mt: "multipart/form-data", want: false},
		{mt: "", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.mt, func(t *testing.T) {
			if got := SupportedBodyMediaType(tt.mt); got != tt.want {
				t.Errorf("SupportedBodyMediaType(%q) = %v, want %v", tt.mt, got, tt.want)
			}
		})
	}
}

func TestToYAML(t *testing.T) {
	t.Run("JSON input is rendered as YAML", func(t *testing.T) {
		got, err := ToYAML([]byte(`{"name":"fido","count":2,"enabled":true,"tags":["a","b"]}`))
		if err != nil {
			t.Fatalf("ToYAML failed: %v", err)
		}
		var parsed map[string]any
		if err := yaml.Unmarshal(got, &parsed); err != nil {
			t.Fatalf("ToYAML output is not valid YAML: %v (output: %s)", err, got)
		}
		want := map[string]any{
			"name":    "fido",
			"count":   float64(2),
			"enabled": true,
			"tags":    []any{"a", "b"},
		}
		if !jsonEqual(parsed, want) {
			t.Errorf("ToYAML output = %#v, want %#v", parsed, want)
		}
	})

	t.Run("YAML input is normalized", func(t *testing.T) {
		got, err := ToYAML([]byte("name: fido\ncount: 2\n"))
		if err != nil {
			t.Fatalf("ToYAML failed: %v", err)
		}
		var parsed map[string]any
		if err := yaml.Unmarshal(got, &parsed); err != nil {
			t.Fatalf("ToYAML output is not valid YAML: %v (output: %s)", err, got)
		}
		if parsed["name"] != "fido" {
			t.Errorf("normalized body name = %v, want fido", parsed["name"])
		}
	})

	t.Run("empty input yields empty output", func(t *testing.T) {
		got, err := ToYAML(nil)
		if err != nil {
			t.Fatalf("ToYAML(nil) failed: %v", err)
		}
		if len(got) != 0 {
			t.Errorf("ToYAML(nil) = %q, want empty", got)
		}
	})

	t.Run("invalid input is an error", func(t *testing.T) {
		if _, err := ToYAML([]byte("\tnot: valid: yaml:\t")); err == nil {
			t.Fatal("expected an error for invalid input")
		}
	})
}

func TestPresentForEditor(t *testing.T) {
	t.Run("YAML and JSON media types get a comment block", func(t *testing.T) {
		for _, mt := range []string{"application/json", "application/yaml"} {
			got, err := presentForEditor([]byte("name: fido\n"), mt)
			if err != nil {
				t.Fatalf("presentForEditor(%q) failed: %v", mt, err)
			}
			if !strings.HasPrefix(string(got), "# Request body") {
				t.Errorf("presentForEditor(%q) should start with the comment block, got: %s", mt, got)
			}
			// The commented content must still parse as YAML with the body intact.
			var parsed map[string]any
			if err := yaml.Unmarshal(got, &parsed); err != nil {
				t.Fatalf("presented body is not valid YAML: %v (presented: %s)", err, got)
			}
			if parsed["name"] != "fido" {
				t.Errorf("presented body name = %v, want fido", parsed["name"])
			}
		}
	})

	t.Run("passthrough media types get no comment", func(t *testing.T) {
		raw := []byte("<doc>hello</doc>")
		got, err := presentForEditor(raw, "application/xml")
		if err != nil {
			t.Fatalf("presentForEditor failed: %v", err)
		}
		if string(got) != string(raw) {
			t.Errorf("presentForEditor = %q, want the input verbatim", got)
		}
	})
}

func TestEncodeRequestBody(t *testing.T) {
	t.Run("YAML and JSON media types are converted", func(t *testing.T) {
		got, err := EncodeRequestBody([]byte("name: fido\n"), "application/json")
		if err != nil {
			t.Fatalf("EncodeRequestBody failed: %v", err)
		}
		var parsed map[string]any
		if err := json.Unmarshal(got, &parsed); err != nil {
			t.Fatalf("output is not valid JSON: %v (output: %s)", err, got)
		}
		if parsed["name"] != "fido" {
			t.Errorf("name = %v, want fido", parsed["name"])
		}
	})

	t.Run("unsupported media types pass through unchanged", func(t *testing.T) {
		raw := []byte("<doc>hello</doc>")
		got, err := EncodeRequestBody(raw, "application/xml")
		if err != nil {
			t.Fatalf("EncodeRequestBody failed: %v", err)
		}
		if string(got) != string(raw) {
			t.Errorf("EncodeRequestBody = %q, want the input unchanged", got)
		}
	})

	t.Run("editor comments are removed on send", func(t *testing.T) {
		commented := []byte("# Request body comment\nname: fido\n")
		for _, mt := range []string{"application/json", "application/yaml"} {
			got, err := EncodeRequestBody(commented, mt)
			if err != nil {
				t.Fatalf("EncodeRequestBody(%q) failed: %v", mt, err)
			}
			if strings.Contains(string(got), "#") {
				t.Errorf("EncodeRequestBody(%q) output should not contain comments: %s", mt, got)
			}
		}
	})
}

func TestFromYAML(t *testing.T) {
	const yamlBody = "name: fido\ncount: 2\nenabled: true\n"

	t.Run("YAML media type renders YAML", func(t *testing.T) {
		for _, mt := range []string{"application/yaml", "text/yaml", "application/x-yaml"} {
			got, err := FromYAML([]byte(yamlBody), mt)
			if err != nil {
				t.Fatalf("FromYAML(%q) failed: %v", mt, err)
			}
			var parsed map[string]any
			if err := yaml.Unmarshal(got, &parsed); err != nil {
				t.Fatalf("FromYAML(%q) output is not valid YAML: %v (output: %s)", mt, err, got)
			}
			if parsed["name"] != "fido" {
				t.Errorf("FromYAML(%q) name = %v, want fido", mt, parsed["name"])
			}
		}
	})

	t.Run("JSON media type renders JSON", func(t *testing.T) {
		for _, mt := range []string{"application/json", "application/geo+json"} {
			got, err := FromYAML([]byte(yamlBody), mt)
			if err != nil {
				t.Fatalf("FromYAML(%q) failed: %v", mt, err)
			}
			var parsed map[string]any
			if err := json.Unmarshal(got, &parsed); err != nil {
				t.Fatalf("FromYAML(%q) output is not valid JSON: %v (output: %s)", mt, err, got)
			}
			if parsed["name"] != "fido" {
				t.Errorf("FromYAML(%q) name = %v, want fido", mt, parsed["name"])
			}
		}
	})

	t.Run("unsupported media types are an error", func(t *testing.T) {
		for _, mt := range []string{"application/xml", "text/plain", ""} {
			_, err := FromYAML([]byte(yamlBody), mt)
			if err == nil {
				t.Errorf("FromYAML(%q): expected an error for unsupported media type", mt)
				continue
			}
			if !strings.Contains(err.Error(), "unsupported request body media type") {
				t.Errorf("FromYAML(%q) error %q should mention the unsupported media type", mt, err)
			}
		}
	})

	t.Run("invalid YAML input is an error", func(t *testing.T) {
		_, err := FromYAML([]byte("\tnot: valid: yaml:\t"), "application/json")
		if err == nil {
			t.Fatal("expected an error for invalid YAML input")
		}
	})
}

// jsonEqual compares two decoded JSON values.
func jsonEqual(a, b any) bool {
	aj, err := json.Marshal(a)
	if err != nil {
		return false
	}
	bj, err := json.Marshal(b)
	if err != nil {
		return false
	}
	return string(aj) == string(bj)
}
