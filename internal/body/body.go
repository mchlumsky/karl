package body

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/speakeasy-api/openapi/jsonschema/oas3"
	"go.yaml.in/yaml/v3"

	"github.com/mchlumsky/karl/internal/helpers"
)

// ErrEditorCancelled is returned when the editor exits without saving the
// temporary body file (e.g. vim's :q! or nano's Ctrl-X → N): the user backed
// out, so the request must not be sent.
var ErrEditorCancelled = errors.New("editor exited without saving")

// RequestBody describes an operation's request body as extracted from the spec.
type RequestBody struct {
	MediaType string      // media type to send as Content-Type ("" if unknown)
	Schema    *BodySchema // schema tree used to generate an example body
	Example   []byte      // example body declared in the spec, if any
}

// BodySchema is a simplified, spec-agnostic view of a JSON Schema, used to
// generate example request bodies.
type BodySchema struct {
	TypeName    string // "object", "array", "string", "integer", "number", "boolean", or ""
	Format      string
	Enum        []string
	Def         string          // JSON-encoded default value, "" if none
	Description string          // spec-declared description, "" if none
	Required    map[string]bool // object property names the schema marks as required
	Props       []BodyProp
	Items       *BodySchema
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
		TypeName: TypeName(s),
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

	bs.Description = strings.TrimSpace(helpers.PointerOr(s.Description, ""))

	if len(s.Required) > 0 {
		bs.Required = make(map[string]bool, len(s.Required))
		for _, name := range s.Required {
			if name != "" {
				bs.Required[name] = true
			}
		}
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

// mergeProps appends props from other that are not already present in bs and
// merges the required-property sets (a property is required if any merged
// member marks it required).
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
	for name := range other.Required {
		if bs.Required == nil {
			bs.Required = make(map[string]bool)
		}
		bs.Required[name] = true
	}
}

// TypeName extracts the primary type name from a schema's type field.
// OpenAPI 3.1 allows type to be an array (e.g. ["string", "null"]); the first
// non-"null" entry is used.
func TypeName(s *oas3.Schema) string {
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
// saved bytes. Exiting the editor without saving cancels the operation and
// yields ErrEditorCancelled. YAML and JSON media types are presented as YAML; any other
// media type is presented verbatim (the saved bytes are sent unchanged). When
// the spec declares a schema, each field is annotated with a "# required" or
// "# optional" comment; the comments are dropped when the edited body is
// parsed and sent.
func EditRequestBody(rb *RequestBody) ([]byte, error) {
	var mediaType string
	if rb != nil {
		mediaType = rb.MediaType
	}
	prefill := ExampleBody(rb)
	if rb != nil && rb.Schema != nil && SupportedBodyMediaType(mediaType) {
		if annotated, err := annotateRequired(prefill, rb.Schema); err == nil {
			prefill = annotated
		}
	}
	return EditRawBody(prefill, mediaType)
}

// annotateRequired adds a YAML comment above each field of prefill — "# required"
// or "# optional" — based on the schema's required list, so the user can see
// which fields are needed when composing the body in $EDITOR. The comments are
// dropped when the saved body is parsed for sending. prefill must be parseable
// as YAML (JSON counts); if it is not, the input is returned unchanged.
func annotateRequired(prefill []byte, schema *BodySchema) ([]byte, error) {
	if len(prefill) == 0 || schema == nil {
		return prefill, nil
	}
	var node yaml.Node
	if err := yaml.Unmarshal(prefill, &node); err != nil {
		return prefill, nil
	}
	annotateNode(&node, schema)
	toBlockStyle(&node)
	out, err := yaml.Marshal(&node)
	if err != nil {
		return prefill, nil
	}
	return out, nil
}

// separateAnnotations inserts an empty line above each field-annotation group
// in a presented body — the "# required"/"# optional" comment and any
// description comment directly above it — unless there is no text above the
// group (start of the file or an existing empty line). header holds the editor's
// fixed comment block, whose lines are never treated as part of a group.
func separateAnnotations(yamlBytes []byte, header string) []byte {
	headerLines := make(map[string]bool)
	for _, l := range strings.Split(strings.TrimRight(header, "\n"), "\n") {
		headerLines[strings.TrimSpace(l)] = true
	}
	lines := strings.Split(string(yamlBytes), "\n")
	// Mark the first line of each annotation group that needs an empty line
	// above it.
	mark := make([]bool, len(lines))
	for i, line := range lines {
		if !isAnnotationComment(line) {
			continue
		}
		// Walk back over the group's description comment lines (any comment
		// line that is not part of the editor's header block).
		top := i
		for top > 0 && isCommentLine(lines[top-1]) && !headerLines[strings.TrimSpace(lines[top-1])] {
			top--
		}
		if top > 0 && strings.TrimSpace(lines[top-1]) != "" {
			mark[top] = true
		}
	}
	out := make([]string, 0, len(lines)+16)
	for i, line := range lines {
		if mark[i] {
			out = append(out, "")
		}
		out = append(out, line)
	}
	return []byte(strings.Join(out, "\n"))
}

// isCommentLine reports whether the line is a YAML comment, allowing leading
// whitespace and sequence-item dashes.
func isCommentLine(line string) bool {
	t := strings.TrimSpace(line)
	t = strings.TrimPrefix(t, "- ")
	return strings.HasPrefix(t, "#")
}

// isAnnotationComment reports whether the line is a "# required" or
// "# optional" annotation comment, allowing sequence-item indentation (e.g.
// "    - # required").
func isAnnotationComment(line string) bool {
	t := strings.TrimSpace(line)
	t = strings.TrimPrefix(t, "- ")
	return t == "# required" || t == "# optional"
}

// annotateNode walks a YAML node tree alongside a schema, adding a "# required"
// or "# optional" comment above every field of an object mapping. Nested
// objects and array items are annotated against their corresponding schemas.
func annotateNode(node *yaml.Node, schema *BodySchema) {
	if node == nil || schema == nil {
		return
	}
	switch node.Kind {
	case yaml.DocumentNode:
		if len(node.Content) > 0 {
			annotateNode(node.Content[0], schema)
		}
	case yaml.MappingNode:
		for i := 0; i+1 < len(node.Content); i += 2 {
			key, value := node.Content[i], node.Content[i+1]
			var propSchema *BodySchema
			for _, p := range schema.Props {
				if p.Name == key.Value {
					propSchema = p.Schema
					break
				}
			}
			if key.Kind == yaml.ScalarNode {
				comment := "# optional"
				if schema.Required[key.Value] {
					comment = "# required"
				}
				if propSchema != nil && propSchema.Description != "" {
					comment = "# " + propSchema.Description + "\n" + comment
				}
				key.HeadComment = comment
			}
			annotateNode(value, propSchema)
		}
	case yaml.SequenceNode:
		for _, item := range node.Content {
			annotateNode(item, schema.Items)
		}
	}
}

// EditRawBody opens the editor named by $EDITOR (falling back to vi) on a
// temporary file pre-populated with prefill and returns the edited bytes once
// the editor exits. Exiting without saving cancels the operation and yields
// ErrEditorCancelled. YAML and JSON media types are rendered as YAML for the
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
	header := editorCommentBlock(mediaType)
	return separateAnnotations(append(header, yamlData...), string(header)), nil
}

// editorCommentBlock returns the YAML comment block prepended to bodies
// presented in the editor for YAML and JSON media types. The block is dropped
// automatically when the edited body is parsed and converted on send.
func editorCommentBlock(mediaType string) []byte {
	return []byte(fmt.Sprintf(`# Request body for this operation, presented as YAML.
# Edit it, then save and exit the editor to send the request.
# Exiting without saving cancels the request.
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
// When the editor exits without writing the file back (e.g. vim's :q!), the
// operation is cancelled and ErrEditorCancelled is returned.
func editFile(prefill []byte, ext string) ([]byte, error) {
	tmpName, err := writeTempBody(prefill, ext)
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.Remove(tmpName) }()

	before, err := os.Stat(tmpName)
	if err != nil {
		return nil, fmt.Errorf("failed to stat temporary request body file: %w", err)
	}

	editor := editorCommand()
	cmd := exec.Command(editor[0], append(editor[1:], tmpName)...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("editor %q failed: %w", editor[0], err)
	}

	// Editors touch the file on every save, even when the content is
	// unchanged, so an untouched file means the user exited without saving.
	after, err := os.Stat(tmpName)
	if err != nil {
		return nil, fmt.Errorf("failed to read edited request body: %w", err)
	}
	if !fileWritten(before, after) {
		return nil, ErrEditorCancelled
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

// fileWritten reports whether the editor saved the file: a save changes its
// size or modification time (or replaces it with a new file, changing the
// inode), so an unchanged stat means the user exited without saving.
func fileWritten(before, after os.FileInfo) bool {
	return before.Size() != after.Size() ||
		!before.ModTime().Equal(after.ModTime()) ||
		!os.SameFile(before, after)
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
// body can be presented in the editor in a single consistent format. Comments
// are preserved. Empty input yields empty output.
func ToYAML(data []byte) ([]byte, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, nil
	}
	var node yaml.Node
	if err := yaml.Unmarshal(data, &node); err != nil {
		return nil, fmt.Errorf("failed to parse request body as YAML: %w", err)
	}
	toBlockStyle(&node)
	out, err := yaml.Marshal(&node)
	if err != nil {
		return nil, fmt.Errorf("failed to render request body as YAML: %w", err)
	}
	return out, nil
}

// toBlockStyle resets every node's style to the default, so collections
// parsed from JSON (which carry flow style) and quoted scalars are rendered
// as plain block YAML; the encoder re-quotes scalars when needed. Comments
// are left untouched.
func toBlockStyle(node *yaml.Node) {
	if node == nil {
		return
	}
	node.Style = 0
	for _, child := range node.Content {
		toBlockStyle(child)
	}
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
