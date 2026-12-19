package body

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/speakeasy-api/openapi/jsonschema/oas3"
	"go.yaml.in/yaml/v3"

	"karl/internal/helpers"
)

// RequestBody describes an operation's request body as extracted from the spec.
type RequestBody struct {
	MediaType string      // media type to send as Content-Type ("" if unknown)
	Schema    *BodySchema // schema tree used to generate an example body
	Example   []byte      // example body declared in the spec, if any
}

// BodySchema is a simplified, spec-agnostic view of a JSON Schema, used to
// generate example request bodies.
type BodySchema struct {
	TypeName string // "object", "array", "string", "integer", "number", "boolean", or ""
	Format   string
	Enum     []string
	Def      string // JSON-encoded default value, "" if none
	Props    []BodyProp
	Items    *BodySchema
}

// BodyProp is a single named property of an object schema.
type BodyProp struct {
	Name   string
	Schema *BodySchema
}

// SchemaView resolves a possibly-$ref'd schema wrapper to its concrete schema.
type SchemaView func(*oas3.JSONSchema[oas3.Referenceable]) *oas3.Schema

// BuildBodySchema converts a concrete JSON Schema into a BodySchema tree,
// resolving nested references through view.
func BuildBodySchema(s *oas3.Schema, view SchemaView) *BodySchema {
	if s == nil {
		return nil
	}

	bs := &BodySchema{
		TypeName: schemaTypeName(s),
		Format:   helpers.PointerOr(s.Format, ""),
	}

	for _, val := range s.Enum {
		if str := helpers.ToString(val); str != "" {
			bs.Enum = append(bs.Enum, str)
		}
	}

	if def := renderDefaultJSON(s.Default); def != "" {
		bs.Def = def
	}

	if s.Properties != nil {
		s.Properties.All()(func(name string, wrapper *oas3.JSONSchema[oas3.Referenceable]) bool {
			bs.Props = append(bs.Props, BodyProp{Name: name, Schema: BuildBodySchema(view(wrapper), view)})
			return true
		})
	}

	if s.Items != nil {
		bs.Items = BuildBodySchema(view(s.Items), view)
	}

	// allOf: merge the properties of every member into this schema.
	for _, member := range s.AllOf {
		if merged := BuildBodySchema(view(member), view); merged != nil {
			bs.mergeProps(merged)
			if bs.TypeName == "" {
				bs.TypeName = merged.TypeName
			}
		}
	}

	// oneOf/anyOf: use the first branch as the shape of the body.
	for _, branch := range s.OneOf {
		if built := BuildBodySchema(view(branch), view); built != nil {
			applyComposition(bs, built)
			break
		}
	}
	for _, branch := range s.AnyOf {
		if built := BuildBodySchema(view(branch), view); built != nil {
			applyComposition(bs, built)
			break
		}
	}

	return bs
}

// applyComposition fills in the receiving schema from a oneOf/anyOf branch
// when the receiving schema carries no shape of its own.
func applyComposition(dst, src *BodySchema) {
	if dst.TypeName != "" || len(dst.Props) > 0 {
		return
	}
	*dst = *src
}

// mergeProps appends props from other that are not already present in bs.
func (bs *BodySchema) mergeProps(other *BodySchema) {
	for _, p := range other.Props {
		found := false
		for _, existing := range bs.Props {
			if existing.Name == p.Name {
				found = true
				break
			}
		}
		if !found {
			bs.Props = append(bs.Props, p)
		}
	}
}

// schemaTypeName extracts the primary type name from a schema's type field.
// OpenAPI 3.1 allows type to be an array (e.g. ["string", "null"]); the first
// non-"null" entry is used.
func schemaTypeName(s *oas3.Schema) string {
	if s == nil || s.Type == nil {
		return ""
	}
	if s.Type.IsLeft() {
		for _, t := range s.Type.LeftValue() {
			if string(t) != "null" {
				return string(t)
			}
		}
		return ""
	}
	if s.Type.IsRight() {
		return string(s.Type.RightValue())
	}
	return ""
}

// renderDefaultJSON renders a schema's default value as JSON text, or "" if
// there is none.
func renderDefaultJSON(v any) string {
	node, ok := v.(*yaml.Node)
	if !ok || node == nil || node.Kind == 0 {
		return ""
	}
	var value any
	if err := node.Decode(&value); err != nil {
		return ""
	}
	out, err := json.Marshal(value)
	if err != nil {
		return ""
	}
	return string(out)
}

// generateExampleBody produces an example request body from the schema, or nil
// when there is no schema to generate from.
func generateExampleBody(rb *RequestBody) []byte {
	if rb == nil || rb.Schema == nil {
		return nil
	}
	value := generateValue(rb.Schema)
	if isYAMLMediaType(rb.MediaType) {
		out, err := yaml.Marshal(value)
		if err != nil {
			return nil
		}
		return out
	}
	out, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return nil
	}
	return out
}

// generateValue builds a JSON/YAML-ready value for a schema: enum values and
// defaults are honored, objects are filled with every declared property, and
// arrays get a single generated item.
func generateValue(s *BodySchema) any {
	if s == nil {
		return nil
	}
	if len(s.Enum) > 0 {
		return s.Enum[0]
	}
	if s.Def != "" {
		var raw any
		if err := json.Unmarshal([]byte(s.Def), &raw); err == nil {
			return raw
		}
	}
	switch s.TypeName {
	case "object":
		obj := make(map[string]any, len(s.Props))
		for _, p := range s.Props {
			obj[p.Name] = generateValue(p.Schema)
		}
		return obj
	case "array":
		return []any{generateValue(s.Items)}
	case "integer", "number":
		return 0
	case "boolean":
		return false
	case "string":
		return stringPlaceholder(s.Format)
	default:
		return nil
	}
}

// stringPlaceholder returns a type-appropriate placeholder value for a string
// format, or an empty string for plain strings.
func stringPlaceholder(format string) string {
	switch format {
	case "uuid":
		return "00000000-0000-0000-0000-000000000000"
	case "date-time":
		return "1970-01-01T00:00:00Z"
	case "date":
		return "1970-01-01"
	case "email":
		return "user@example.com"
	case "uri", "url":
		return "https://example.com"
	case "ipv4":
		return "0.0.0.0"
	default:
		return ""
	}
}

// ExampleBody returns the best example request body for rb: the example
// declared in the spec if there is one, otherwise one generated from the
// schema.
func ExampleBody(rb *RequestBody) []byte {
	if rb == nil {
		return nil
	}
	if len(rb.Example) > 0 {
		return rb.Example
	}
	return generateExampleBody(rb)
}

// EditRequestBody opens the editor named by $EDITOR (falling back to vi) on a
// temporary file pre-populated with the example request body and returns the
// saved bytes. YAML and JSON media types are presented as YAML; any other
// media type is presented verbatim (the saved bytes are sent unchanged).
func EditRequestBody(rb *RequestBody) ([]byte, error) {
	var mediaType string
	if rb != nil {
		mediaType = rb.MediaType
	}
	return EditRawBody(ExampleBody(rb), mediaType)
}

// EditRawBody opens the editor named by $EDITOR (falling back to vi) on a
// temporary file pre-populated with prefill and returns the edited bytes once
// the editor exits. YAML and JSON media types are rendered as YAML for the
// editor; any other media type is presented verbatim.
func EditRawBody(prefill []byte, mediaType string) ([]byte, error) {
	presented, err := presentForEditor(prefill, mediaType)
	if err != nil {
		return nil, err
	}
	return editFile(presented, editorFileExt(mediaType))
}

// presentForEditor renders the body for the editor: YAML and JSON media types
// are normalized to YAML and prefixed with a comment block explaining what the
// user is expected to do; anything else is presented verbatim (no comment, since
// the saved bytes are sent unchanged).
func presentForEditor(data []byte, mediaType string) ([]byte, error) {
	if !SupportedBodyMediaType(mediaType) {
		return data, nil
	}
	yamlData, err := ToYAML(data)
	if err != nil {
		return nil, err
	}
	return append([]byte(editorCommentBlock(mediaType)), yamlData...), nil
}

// editorCommentBlock returns the YAML comment block prepended to bodies
// presented in the editor for YAML and JSON media types. The block is dropped
// automatically when the edited body is parsed and converted on send.
func editorCommentBlock(mediaType string) []byte {
	return []byte(fmt.Sprintf(`# Request body for this operation, presented as YAML.
# Edit it, then save and exit the editor to send the request.
# The body is converted to %s (the media type declared by the spec)
# before sending; comments like this block are not sent.
`, mediaType))
}

// editorFileExt returns the file extension for the editor's temporary file:
// YAML and JSON bodies are presented as YAML, XML gets .xml, and everything
// else .txt.
func editorFileExt(mediaType string) string {
	if SupportedBodyMediaType(mediaType) {
		return ".yaml"
	}
	if strings.Contains(strings.ToLower(mediaType), "xml") {
		return ".xml"
	}
	return ".txt"
}

// editFile writes prefill to a new temporary file with the given extension,
// opens $EDITOR on it, and returns the edited bytes once the editor exits.
func editFile(prefill []byte, ext string) ([]byte, error) {
	tmpName, err := writeTempBody(prefill, ext)
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.Remove(tmpName) }()

	editor := editorCommand()
	cmd := exec.Command(editor[0], append(editor[1:], tmpName)...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("editor %q failed: %w", editor[0], err)
	}

	data, err := os.ReadFile(tmpName)
	if err != nil {
		return nil, fmt.Errorf("failed to read edited request body: %w", err)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, fmt.Errorf("request body is empty after editing; nothing to send")
	}
	return data, nil
}

// writeTempBody writes the pre-populated request body to a new temporary file
// with the given extension and returns its path.
func writeTempBody(prefill []byte, ext string) (string, error) {
	f, err := os.CreateTemp("", "karl-body-*"+ext)
	if err != nil {
		return "", fmt.Errorf("failed to create temporary request body file: %w", err)
	}
	defer func() { _ = f.Close() }()

	if _, err := f.Write(prefill); err != nil {
		name := f.Name()
		_ = os.Remove(name)
		return "", fmt.Errorf("failed to write temporary request body file: %w", err)
	}
	if err := f.Close(); err != nil {
		name := f.Name()
		_ = os.Remove(name)
		return "", fmt.Errorf("failed to finalize temporary request body file: %w", err)
	}
	return f.Name(), nil
}

// editorCommand returns the editor invocation split into arguments, falling
// back to vi when $EDITOR is unset or empty.
func editorCommand() []string {
	if v := strings.TrimSpace(os.Getenv("EDITOR")); v != "" {
		return strings.Fields(v)
	}
	return []string{"vi"}
}

// bodyFormat identifies the wire format of a request body media type.
type bodyFormat int

const (
	formatUnsupported bodyFormat = iota
	formatJSON
	formatYAML
)

// SupportedBodyMediaType reports whether mediaType is a supported request body
// media type: JSON (application/json or any +json structured-suffix type) or
// YAML (any type containing yaml or yml).
func SupportedBodyMediaType(mediaType string) bool {
	_, err := classifyMediaType(mediaType)
	return err == nil
}

// classifyMediaType determines the wire format for a request body media type.
// Only YAML and JSON body media types are supported; anything else yields an
// error.
func classifyMediaType(mediaType string) (bodyFormat, error) {
	mt := strings.ToLower(mediaType)
	if i := strings.Index(mt, ";"); i >= 0 {
		mt = strings.TrimSpace(mt[:i])
	}
	switch {
	case mt == "application/json" || strings.HasSuffix(mt, "+json"):
		return formatJSON, nil
	case strings.Contains(mt, "yaml") || strings.Contains(mt, "yml"):
		return formatYAML, nil
	default:
		return formatUnsupported, fmt.Errorf("unsupported request body media type %q: only YAML and JSON request bodies are supported", mediaType)
	}
}

// ToYAML parses data (JSON or YAML) and returns it rendered as YAML, so the
// body can be presented in the editor in a single consistent format. Empty
// input yields empty output.
func ToYAML(data []byte) ([]byte, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, nil
	}
	var value any
	if err := yaml.Unmarshal(data, &value); err != nil {
		return nil, fmt.Errorf("failed to parse request body as YAML: %w", err)
	}
	out, err := yaml.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("failed to render request body as YAML: %w", err)
	}
	return out, nil
}

// EncodeRequestBody converts editor-saved bytes into the wire format for the
// given media type: YAML and JSON media types are converted from their YAML
// editor representation; any other media type is passed through unchanged.
func EncodeRequestBody(data []byte, mediaType string) ([]byte, error) {
	if !SupportedBodyMediaType(mediaType) {
		return data, nil
	}
	return FromYAML(data, mediaType)
}

// FromYAML converts a YAML body (as saved from the editor) into the wire format
// expected for the given media type: JSON for JSON media types, YAML for YAML
// media types. Only YAML and JSON media types are supported; anything else
// yields an error.
func FromYAML(data []byte, mediaType string) ([]byte, error) {
	format, err := classifyMediaType(mediaType)
	if err != nil {
		return nil, err
	}

	var value any
	if err := yaml.Unmarshal(data, &value); err != nil {
		return nil, fmt.Errorf("failed to parse request body as YAML: %w", err)
	}

	switch format {
	case formatJSON:
		out, err := json.MarshalIndent(value, "", "  ")
		if err != nil {
			return nil, fmt.Errorf("failed to render request body as JSON: %w", err)
		}
		return out, nil
	default: // formatYAML
		out, err := yaml.Marshal(value)
		if err != nil {
			return nil, fmt.Errorf("failed to render request body as YAML: %w", err)
		}
		return out, nil
	}
}

// PickMediaType chooses the media type to send for a request body: JSON first,
// then any structured-suffix type (+json), then the first type declared by the
// spec. Returns "" when there are none.
func PickMediaType(types []string) string {
	for _, mt := range types {
		if mt == "application/json" {
			return mt
		}
	}
	for _, mt := range types {
		if strings.HasSuffix(mt, "+json") {
			return mt
		}
	}
	if len(types) > 0 {
		return types[0]
	}
	return ""
}

// isYAMLMediaType reports whether the media type represents YAML.
func isYAMLMediaType(mediaType string) bool {
	return strings.Contains(mediaType, "yaml") || strings.Contains(mediaType, "yml")
}

// YamlNodeToBytes renders a YAML value node (e.g. a spec-declared example) as
// bytes formatted for the given media type.
func YamlNodeToBytes(node *yaml.Node, mediaType string) []byte {
	if node == nil || node.Kind == 0 {
		return nil
	}
	var value any
	if err := node.Decode(&value); err != nil {
		return nil
	}
	if isYAMLMediaType(mediaType) {
		out, err := yaml.Marshal(value)
		if err != nil {
			return nil
		}
		return out
	}
	out, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return nil
	}
	return out
}
