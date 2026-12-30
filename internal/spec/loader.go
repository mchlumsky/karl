package spec

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/speakeasy-api/openapi/jsonschema/oas3"
	"github.com/speakeasy-api/openapi/marshaller"
	"github.com/speakeasy-api/openapi/openapi"
	"github.com/speakeasy-api/openapi/references"
	"github.com/speakeasy-api/openapi/swagger"
	"go.yaml.in/yaml/v3"

	"github.com/mchlumsky/karl/internal/body"
	"github.com/mchlumsky/karl/internal/helpers"
)

// DetectFormat checks the first bytes of a file to determine if it's OpenAPI 3.x or Swagger 2.0.
func DetectFormat(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("failed to read file: %w", err)
	}
	return detectFormat(data)
}

// detectFormat determines the spec format from the specification content. It
// parses the content as YAML (JSON is valid YAML) and looks for a version
// marker ("openapi" or "swagger") among the top-level mapping keys, so the
// detection does not depend on formatting, comments, or key order.
func detectFormat(data []byte) (string, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return "unknown", fmt.Errorf("empty file")
	}

	var node yaml.Node
	if err := yaml.Unmarshal(data, &node); err != nil {
		return "unknown", fmt.Errorf("unrecognized format (file is not valid YAML/JSON)")
	}

	root := &node
	if root.Kind == yaml.DocumentNode {
		if len(root.Content) == 0 {
			return "unknown", fmt.Errorf("empty file")
		}
		root = root.Content[0]
	}

	if root.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(root.Content); i += 2 {
			switch root.Content[i].Value {
			case "openapi":
				return "openapi", nil
			case "swagger":
				return "swagger", nil
			}
		}
	}

	return "unknown", fmt.Errorf("unrecognized format (no openapi or swagger version key)")
}

// LoadSpec parses the spec file at path and returns it as a SpecDoc.
func LoadSpec(ctx context.Context, path string) (SpecDoc, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read file: %w", err)
	}
	return ParseSpec(ctx, data)
}

// ParseSpec parses specification bytes (e.g. a specification fetched from a
// remote http/https URL) and returns it as a SpecDoc.
func ParseSpec(ctx context.Context, data []byte) (SpecDoc, error) {
	format, err := detectFormat(data)
	if err != nil {
		return nil, err
	}

	switch format {
	case "openapi":
		doc, _, err := openapi.Unmarshal(ctx, strings.NewReader(string(data)))
		if err != nil {
			return nil, fmt.Errorf("failed to parse OpenAPI spec: %w", err)
		}
		return &openAPIDoc{doc}, nil

	case "swagger":
		doc, _, err := swagger.Unmarshal(ctx, strings.NewReader(string(data)))
		if err != nil {
			return nil, fmt.Errorf("failed to parse Swagger spec: %w", err)
		}
		return &swaggerDoc{doc}, nil

	default:
		return nil, errors.New("unknown spec format")
	}
}

// --- OpenAPI 3.x document wrapper ---

type openAPIDoc struct {
	doc *openapi.OpenAPI
}

func (d *openAPIDoc) Kind() string { return "openapi" }
func (d *openAPIDoc) PathItems() []PathItem {
	return extractPathItemsFromOpenAPI(d.doc)
}

// BaseURL returns the first declared server URL, or "" if the spec declares none.
// Note: we use the raw Servers field rather than GetServers(), which synthesizes
// a default server of "/" when none is declared.
func (d *openAPIDoc) BaseURL() string {
	if d.doc == nil || len(d.doc.Servers) == 0 {
		return ""
	}
	return d.doc.Servers[0].GetURL()
}

// --- Swagger 2.0 document wrapper ---

type swaggerDoc struct {
	doc *swagger.Swagger
}

func (d *swaggerDoc) Kind() string { return "swagger" }
func (d *swaggerDoc) PathItems() []PathItem {
	return extractPathItemsFromSwagger(d.doc)
}

// BaseURL assembles the base URL from the Swagger 2.0 scheme/host/basePath fields,
// or "" if no host is declared.
func (d *swaggerDoc) BaseURL() string {
	if d.doc == nil {
		return ""
	}
	host := d.doc.GetHost()
	if host == "" {
		return ""
	}
	scheme := "http"
	if schemes := d.doc.GetSchemes(); len(schemes) > 0 && schemes[0] != "" {
		scheme = schemes[0]
	}
	return scheme + "://" + host + d.doc.GetBasePath()
}

// --- Extraction from OpenAPI 3.x ---

func extractPathItemsFromOpenAPI(doc *openapi.OpenAPI) []PathItem {
	if doc.Paths == nil {
		return nil
	}

	var items []PathItem
	for path, ref := range doc.Paths.All() {
		item := ref.GetObject()
		if item == nil || (!ref.IsResolved() && ref.IsReference()) {
			continue
		}

		for methodStr, op := range item.All() {
			if op == nil {
				continue
			}

			method := openapi.HTTPMethod(methodStr)
			params := collectOpenAPIParams(doc, item, op, path)
			items = append(items, PathItem{
				Path:   path,
				Method: strings.ToUpper(string(method)),
				Operation: Operation{
					OperationID: helpers.PointerOr(op.OperationID, ""),
					Summary:     helpers.PointerOr(op.Summary, ""),
					Tags:        op.Tags,
					Description: helpers.PointerOr(op.Description, ""),
					Body:        extractOpenAPIRequestBody(context.Background(), doc, op.RequestBody),
				},
				Parameters: params,
			})
		}
	}
	return items
}

func collectOpenAPIParams(doc *openapi.OpenAPI, item *openapi.PathItem, op *openapi.Operation, path string) map[string][]Param {
	params := make(map[string][]Param)

	allParamRefs := make([]*openapi.ReferencedParameter, 0, len(op.Parameters)+len(item.Parameters))
	allParamRefs = append(allParamRefs, op.Parameters...)
	allParamRefs = append(allParamRefs, item.Parameters...)

	seen := make(map[string]bool)
	for _, ref := range allParamRefs {
		p := resolveOpenAPIParameter(context.Background(), doc, ref)
		if p != nil {
			// Dedupe on location + name: the same name may legitimately appear in
			// more than one location (e.g. a header and a query parameter).
			key := string(p.In) + "/" + p.Name
			if seen[key] {
				continue
			}
			seen[key] = true

			var schema *SchemaInfo
			if p.Schema != nil && p.Schema.IsSchema() {
				schema = extractSchemaFromJSONSchema(p.Schema.GetSchema())
			}

			prm := Param{
				Name:   p.Name,
				In:     string(p.In),
				Desc:   helpers.PointerOr(p.Description, ""),
				Schema: schema,
			}
			if p.Required != nil {
				prm.Required = *p.Required
			} else if p.In == openapi.ParameterInPath {
				prm.Required = true
			}

			params[string(p.In)] = append(params[string(p.In)], prm)
		}
	}
	return params
}

// resolveOpenAPIParameter resolves a possibly-$ref'd parameter reference against
// the OpenAPI document and returns its concrete parameter, or nil. Resolution
// errors (e.g. unresolvable external refs) are tolerated: the parameter is
// skipped, mirroring how unresolvable schema references fall back to the
// unresolved view.
func resolveOpenAPIParameter(ctx context.Context, doc *openapi.OpenAPI, ref *openapi.ReferencedParameter) *openapi.Parameter {
	if ref == nil {
		return nil
	}
	if ref.IsReference() {
		_, _ = ref.Resolve(ctx, openapi.ResolveOptions{RootDocument: doc, DisableExternalRefs: true})
	}
	return ref.GetObject()
}

// --- Extraction from Swagger 2.0 ---

func extractPathItemsFromSwagger(doc *swagger.Swagger) []PathItem {
	if doc.Paths == nil {
		return nil
	}

	var items []PathItem
	seenPaths := make(map[string]bool)
	for path, ref := range doc.Paths.All() {
		if ref == nil {
			continue
		}
		if r := ref.GetRef(); r != "" {
			key, item, ok := resolveSwaggerPathItemRef(doc, r)
			if !ok {
				continue
			}
			ref, path = item, key
		}
		// An alias and its target would otherwise produce duplicate commands;
		// keep one entry per resolved path.
		if seenPaths[path] {
			continue
		}
		seenPaths[path] = true

		for method, op := range ref.All() {
			if op == nil {
				continue
			}

			params := collectSwaggerParams(doc, ref, op)
			items = append(items, PathItem{
				Path:   path,
				Method: strings.ToUpper(string(method)),
				Operation: Operation{
					OperationID: helpers.PointerOr(op.OperationID, ""),
					Summary:     helpers.PointerOr(op.Summary, ""),
					Tags:        op.Tags,
					Description: helpers.PointerOr(op.Description, ""),
					Body:        extractSwaggerRequestBody(doc, op),
				},
				Parameters: params,
			})
		}
	}
	return items
}

// resolveSwaggerPathItemRef resolves a local JSON pointer reference to a
// Swagger 2.0 path item (e.g. "#/paths/~1widgets") against the document's
// paths, following chained references. It returns the resolved path key and
// path item, or found=false when the reference is external, cyclic, or points
// at something that does not exist.
func resolveSwaggerPathItemRef(doc *swagger.Swagger, ref string) (string, *swagger.PathItem, bool) {
	if doc == nil || doc.Paths == nil || !strings.HasPrefix(ref, "#/paths/") {
		return "", nil, false
	}
	seen := make(map[string]bool)
	current := ref
	for range 10 {
		if seen[current] {
			return "", nil, false // cyclic reference chain
		}
		seen[current] = true
		key := unescapeJSONPointer(strings.TrimPrefix(current, "#/paths/"))
		if key == "" || key[0] != '/' {
			return "", nil, false
		}
		item, ok := doc.Paths.Get(key)
		if !ok || item == nil {
			return "", nil, false
		}
		r := item.GetRef()
		if r == "" {
			return key, item, true
		}
		current = r
	}
	return "", nil, false
}

// unescapeJSONPointer decodes an RFC 6901 JSON pointer fragment: "~1" decodes
// to "/" and "~0" to "~". The "~1" replacement must happen before "~0" so
// that encoded tildes survive decoding.
func unescapeJSONPointer(s string) string {
	s = strings.ReplaceAll(s, "~1", "/")
	return strings.ReplaceAll(s, "~0", "~")
}

func collectSwaggerParams(doc *swagger.Swagger, pathItem *swagger.PathItem, op *swagger.Operation) map[string][]Param {
	params := make(map[string][]Param)

	allParamRefs := make([]*swagger.ReferencedParameter, 0, len(op.Parameters)+len(pathItem.Parameters))
	allParamRefs = append(allParamRefs, op.Parameters...)
	allParamRefs = append(allParamRefs, pathItem.Parameters...)

	seen := make(map[string]bool)
	for _, ref := range allParamRefs {
		p := resolveSwaggerParameter(doc, ref)
		if p != nil {
			// Dedupe on location + name: the same name may legitimately appear in
			// more than one location (e.g. a header and a query parameter).
			key := string(p.In) + "/" + p.Name
			if seen[key] {
				continue
			}
			seen[key] = true

			var schema *SchemaInfo
			if p.Schema != nil && p.Schema.IsSchema() {
				schema = extractSchemaFromJSONSchema(p.Schema.GetSchema())
			} else if p.Type != nil {
				schema = &SchemaInfo{JSONType: *p.Type, Format: helpers.PointerOr(p.Format, ""), IsArray: *p.Type == "array"}
			}

			// Swagger 2.0 keeps enum values at the parameter level, not in a schema.
			if len(p.Enum) > 0 {
				if schema == nil {
					schema = &SchemaInfo{}
				}
				for _, val := range p.Enum {
					str := helpers.ToString(val)
					if str != "" {
						schema.Enum = append(schema.Enum, str)
					}
				}
			}

			prm := Param{
				Name:   p.Name,
				In:     string(p.In),
				Desc:   p.GetDescription(),
				Schema: schema,
			}
			if p.Required != nil {
				prm.Required = *p.Required
			} else if p.In == swagger.ParameterInPath {
				prm.Required = true
			}

			params[string(p.In)] = append(params[string(p.In)], prm)
		}
	}
	return params
}

// resolveSwaggerParameter resolves a possibly-$ref'd parameter against a Swagger
// 2.0 document and returns its concrete parameter, or nil. The library does not
// resolve Swagger 2.0 parameter references, so local references like
// "#/parameters/page" are looked up directly in the document's top-level
// parameters object (mirroring lookupSwaggerRef for schemas).
func resolveSwaggerParameter(doc *swagger.Swagger, ref *swagger.ReferencedParameter) *swagger.Parameter {
	if ref == nil {
		return nil
	}
	if ref.IsReference() {
		if name := localRefName(ref.GetReference().String(), "parameters"); name != "" && doc != nil && doc.Parameters != nil {
			if p, ok := doc.Parameters.Get(name); ok {
				return p
			}
		}
		return nil
	}
	return ref.Object
}

// --- Request body extraction ---

// extractOpenAPIRequestBody pulls the request body definition from an OpenAPI
// 3.x operation, resolving $refs against the document's components.
func extractOpenAPIRequestBody(ctx context.Context, doc *openapi.OpenAPI, rb *openapi.ReferencedRequestBody) *body.RequestBody {
	if rb == nil {
		return nil
	}
	rbObj := rb.GetObject()
	if rbObj == nil {
		return nil
	}
	content := rbObj.GetContent()
	if content == nil {
		return nil
	}

	var types []string
	content.All()(func(mt string, _ *openapi.MediaType) bool {
		types = append(types, mt)
		return true
	})

	reqBody := &body.RequestBody{MediaType: body.PickMediaType(types)}
	if reqBody.MediaType == "" {
		return reqBody
	}

	content.All()(func(mt string, mtv *openapi.MediaType) bool {
		if mt == reqBody.MediaType {
			reqBody.Schema = body.BuildBodySchema(resolveOpenAPISchema(ctx, doc, mtv.Schema), openAPISchemaView(ctx, doc))
			reqBody.Example = extractMediaTypeExample(mtv, reqBody.MediaType)
			return false
		}
		return true
	})
	return reqBody
}

// openAPISchemaView returns a body.SchemaView that resolves schema wrappers against
// the given OpenAPI document.
func openAPISchemaView(ctx context.Context, doc *openapi.OpenAPI) body.SchemaView {
	return func(wrapper *oas3.JSONSchema[oas3.Referenceable]) *oas3.Schema {
		return resolveOpenAPISchema(ctx, doc, wrapper)
	}
}

// resolveOpenAPISchema resolves a schema wrapper (which may be a $ref) against
// the OpenAPI document and returns its concrete schema, or nil.
func resolveOpenAPISchema(ctx context.Context, root references.ResolutionTarget, wrapper *oas3.JSONSchema[oas3.Referenceable]) *oas3.Schema {
	if wrapper == nil {
		return nil
	}
	if !wrapper.IsReference() {
		return wrapper.GetSchema()
	}
	// Resolution errors (e.g. unresolvable external refs) are tolerated: the
	// unresolved view is used as a best-effort fallback.
	_, _ = wrapper.Resolve(ctx, oas3.ResolveOptions{RootDocument: root, DisableExternalRefs: true})
	if resolved := wrapper.GetResolvedSchema(); resolved != nil {
		return resolved.GetSchema()
	}
	return wrapper.GetSchema()
}

// extractMediaTypeExample returns the first example declared for a media type,
// rendered as bytes for that media type, or nil when none is declared.
func extractMediaTypeExample(mtv *openapi.MediaType, mediaType string) []byte {
	if mtv == nil {
		return nil
	}
	// The singular example field takes precedence over the examples map.
	if node := mtv.Example; node != nil && node.Kind != 0 {
		if out := body.YamlNodeToBytes(node, mediaType); len(out) > 0 {
			return out
		}
	}
	if mtv.Examples == nil {
		return nil
	}
	var out []byte
	mtv.Examples.All()(func(_ string, ex *openapi.ReferencedExample) bool {
		if out != nil || ex == nil || ex.Object == nil {
			return false
		}
		if node := ex.Object.GetValue(); node != nil && node.Kind != 0 {
			out = body.YamlNodeToBytes(node, mediaType)
			return false
		}
		return true
	})
	return out
}

// extractSwaggerRequestBody pulls the request body definition from a Swagger
// 2.0 operation. Swagger 2.0 declares the body as a parameter with in: body.
func extractSwaggerRequestBody(doc *swagger.Swagger, op *swagger.Operation) *body.RequestBody {
	if doc == nil || op == nil {
		return nil
	}
	for _, pref := range op.Parameters {
		if pref == nil || pref.Object == nil {
			continue
		}
		p := pref.Object
		if p.In != swagger.ParameterInBody {
			continue
		}

		reqBody := &body.RequestBody{MediaType: pickSwaggerConsumes(doc, op)}
		if p.Schema != nil {
			reqBody.Schema = body.BuildBodySchema(lookupSwaggerRef(doc, p.Schema), swaggerSchemaView(doc))
		}
		reqBody.Example = extractSwaggerParamExample(p)
		return reqBody
	}
	return nil
}

// pickSwaggerConsumes chooses the media type to send for a Swagger 2.0 body:
// the operation's consumes list first, then the document-level list, defaulting
// to application/json when neither declares anything.
func pickSwaggerConsumes(doc *swagger.Swagger, op *swagger.Operation) string {
	if mt := body.PickMediaType(op.Consumes); mt != "" {
		return mt
	}
	if mt := body.PickMediaType(doc.GetConsumes()); mt != "" {
		return mt
	}
	return "application/json"
}

// swaggerSchemaView returns a body.SchemaView that resolves schema wrappers against
// a Swagger 2.0 document's definitions.
func swaggerSchemaView(doc *swagger.Swagger) body.SchemaView {
	return func(wrapper *oas3.JSONSchema[oas3.Referenceable]) *oas3.Schema {
		return lookupSwaggerRef(doc, wrapper)
	}
}

// lookupSwaggerRef resolves a possibly-$ref'd schema wrapper against a Swagger
// 2.0 document's definitions and returns its concrete schema, or nil. The
// library's Resolve does not support Swagger 2.0 definitions, so local
// references are looked up directly.
func lookupSwaggerRef(doc *swagger.Swagger, wrapper *oas3.JSONSchema[oas3.Referenceable]) *oas3.Schema {
	if wrapper == nil {
		return nil
	}
	if wrapper.IsReference() {
		if doc != nil && doc.Definitions != nil {
			if name := definitionName(wrapper.GetRef().String()); name != "" {
				if def, ok := doc.Definitions.Get(name); ok {
					return def.GetSchema()
				}
			}
		}
		return nil
	}
	return wrapper.GetSchema()
}

// definitionName extracts a definition name from a local JSON pointer
// reference like "#/definitions/PetInput".
func definitionName(ref string) string {
	return localRefName(ref, "definitions")
}

// localRefName extracts the name segment from a local JSON pointer reference
// like "#/definitions/PetInput" or "#/parameters/page". It returns "" when the
// reference is not a local pointer into the given section.
func localRefName(ref, section string) string {
	ref = strings.TrimPrefix(ref, "#/")
	parts := strings.Split(ref, "/")
	if len(parts) >= 2 && parts[0] == section {
		return parts[1]
	}
	return ""
}

// extractSwaggerParamExample returns the first example declared via an
// x-examples (or examples) extension on a body parameter, or nil.
func extractSwaggerParamExample(p *swagger.Parameter) []byte {
	ext := p.GetExtensions()
	if ext == nil {
		return nil
	}
	core := ext.GetCore()
	if core == nil {
		return nil
	}
	var node *yaml.Node
	core.All()(func(key string, v marshaller.Node[*yaml.Node]) bool {
		if node != nil {
			return false
		}
		if lower := strings.ToLower(key); lower == "x-examples" || lower == "examples" {
			if v.Value != nil && v.Value.Kind != 0 {
				node = firstMappingValue(v.Value)
				return false
			}
		}
		return true
	})
	if node == nil {
		return nil
	}
	return body.YamlNodeToBytes(node, "application/json")
}

// firstMappingValue returns the first value node of a YAML mapping node, or the
// node itself when it is not a mapping.
func firstMappingValue(node *yaml.Node) *yaml.Node {
	if node == nil {
		return nil
	}
	if node.Kind == yaml.MappingNode && len(node.Content) >= 2 {
		return node.Content[1]
	}
	return node
}

// --- Schema helpers ---

func extractSchemaFromJSONSchema(schema *oas3.Schema) *SchemaInfo {
	if schema == nil {
		return nil
	}

	s := &SchemaInfo{}
	s.JSONType = body.TypeName(schema)
	s.IsArray = s.JSONType == "array"
	if schema.Format != nil {
		s.Format = *schema.Format
	}
	if schema.Pattern != nil {
		s.Pattern = *schema.Pattern
	}
	if schema.Minimum != nil {
		min := float64(*schema.Minimum)
		s.MinMax = &MinMaxInfo{Min: min}
	}
	if schema.Maximum != nil {
		max := float64(*schema.Maximum)
		if s.MinMax == nil {
			s.MinMax = &MinMaxInfo{}
		}
		s.MinMax.Max = max
	}

	for _, val := range schema.Enum {
		str := helpers.ToString(val)
		if str != "" {
			if s.Enum == nil {
				s.Enum = make([]string, 0)
			}
			s.Enum = append(s.Enum, str)
		}
	}

	return s
}

// PathParamOrder orders params so that path parameters appear first, in the
// order their placeholders occur in path; remaining params follow.
func PathParamOrder(path string, params []Param) []Param {
	var placeholders []string
	inPlaceholder := false
	currentName := strings.Builder{}

	for _, ch := range path {
		switch ch {
		case '{':
			if !inPlaceholder {
				inPlaceholder = true
			}
		case '}':
			inPlaceholder = false
			if currentName.Len() > 0 {
				placeholders = append(placeholders, currentName.String())
				currentName.Reset()
			}
		default:
			if inPlaceholder {
				currentName.WriteRune(ch)
			}
		}
	}

	var result []Param
	for _, ph := range placeholders {
		for _, p := range params {
			if p.Name == ph {
				result = append(result, p)
			}
		}
	}

	for _, p := range params {
		found := slices.Contains(placeholders, p.Name)
		if !found {
			result = append(result, p)
		}
	}

	return result
}
