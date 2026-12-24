package spec

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// findParam locates a parameter by name and location ("in") within a path item.
// Empty path/method match any path item.
func findParam(t *testing.T, doc SpecDoc, path, method, in, name string) Param {
	t.Helper()
	for _, pi := range doc.PathItems() {
		if path != "" && pi.Path != path {
			continue
		}
		if method != "" && !strings.EqualFold(pi.Method, method) {
			continue
		}
		for _, p := range pi.Parameters[in] {
			if p.Name == name {
				return p
			}
		}
	}
	t.Fatalf("parameter %q (in %s) not found in spec", name, in)
	return Param{}
}

type schemaWant struct {
	hasSchema bool
	format    string
	pattern   string
	min       float64
	max       float64
	hasBounds bool
	enum      []string
	isArray   bool
}

func checkSchema(t *testing.T, label string, got *SchemaInfo, want schemaWant) {
	t.Helper()
	if want.hasSchema && got == nil {
		t.Errorf("%s: expected schema, got nil", label)
		return
	}
	if !want.hasSchema {
		if got != nil {
			t.Errorf("%s: expected nil schema, got %+v", label, got)
		}
		return
	}
	if got.Format != want.format {
		t.Errorf("%s: format = %q, want %q", label, got.Format, want.format)
	}
	if got.Pattern != want.pattern {
		t.Errorf("%s: pattern = %q, want %q", label, got.Pattern, want.pattern)
	}
	if want.hasBounds {
		if got.MinMax == nil {
			t.Errorf("%s: expected bounds {%g, %g}, got nil", label, want.min, want.max)
		} else {
			if got.MinMax.Min != want.min || got.MinMax.Max != want.max {
				t.Errorf("%s: bounds = {%g, %g}, want {%g, %g}", label, got.MinMax.Min, got.MinMax.Max, want.min, want.max)
			}
		}
	} else if got.MinMax != nil {
		t.Errorf("%s: expected no bounds, got {%g, %g}", label, got.MinMax.Min, got.MinMax.Max)
	}
	if len(want.enum) > 0 {
		if len(got.Enum) != len(want.enum) {
			t.Errorf("%s: enum = %v, want %v", label, got.Enum, want.enum)
		} else {
			for i := range want.enum {
				if got.Enum[i] != want.enum[i] {
					t.Errorf("%s: enum = %v, want %v", label, got.Enum, want.enum)
					break
				}
			}
		}
	} else if len(got.Enum) > 0 {
		t.Errorf("%s: expected no enum, got %v", label, got.Enum)
	}
	if got.IsArray != want.isArray {
		t.Errorf("%s: IsArray = %v, want %v", label, got.IsArray, want.isArray)
	}
}

// openapiVersionFixtures lists the parameter-schema fixtures to run the shared
// OpenAPI matrix against.
var openapiVersionFixtures = []string{
	"../../testdata/fixture-param-schemas/openapi.yaml",     // 3.0.3
	"../../testdata/fixture-param-schemas/openapi-3.1.yaml", // 3.1.0
	"../../testdata/fixture-param-schemas/openapi-3.2.yaml", // 3.2.0
}

// sharedOpenAPIMatrix is the parameter schema expectation table shared by all
// OpenAPI 3.x fixture versions.
var sharedOpenAPIMatrix = []struct {
	param string
	in    string
	want  schemaWant
}{
	// Path param declared at path-item level, with bounds.
	{"widgetId", "path", schemaWant{hasSchema: true, format: "int64", min: 1, max: 1000000, hasBounds: true}},
	// String enum.
	{"filter", "query", schemaWant{hasSchema: true, enum: []string{"all", "open", "closed"}}},
	// Integer bounds.
	{"limit", "query", schemaWant{hasSchema: true, min: 1, max: 100, hasBounds: true}},
	// Number with minimum only (max defaults to 0 in SchemaInfo).
	{"threshold", "query", schemaWant{hasSchema: true, format: "double", min: 0.5, hasBounds: true}},
	// Boolean: schema present but no format/pattern/bounds/enum.
	{"active", "query", schemaWant{hasSchema: true}},
	// Array type: repeatable flag support (IsArray).
	{"tags", "query", schemaWant{hasSchema: true, isArray: true}},
	// String formats.
	{"created", "query", schemaWant{hasSchema: true, format: "date-time"}},
	{"createdDate", "query", schemaWant{hasSchema: true, format: "date"}},
	{"email", "query", schemaWant{hasSchema: true, format: "email"}},
	{"token", "query", schemaWant{hasSchema: true, format: "password"}},
	{"uuidParam", "query", schemaWant{hasSchema: true, format: "uuid"}},
	{"byteParam", "query", schemaWant{hasSchema: true, format: "byte"}},
	// Pattern constraints.
	{"X-Request-ID", "header", schemaWant{hasSchema: true, pattern: "^[a-f0-9-]+$"}},
	{"patternStr", "query", schemaWant{hasSchema: true, pattern: "^[A-Z]{3}-[0-9]{4}$"}},
	// Integer enum values are stringified.
	{"enumInt", "query", schemaWant{hasSchema: true, enum: []string{"1", "2", "3"}}},
	// Cookie param with plain string schema.
	{"session", "cookie", schemaWant{hasSchema: true}},
	// Parameter with no schema block at all.
	{"noSchema", "query", schemaWant{hasSchema: false}},
	// Query param with a bare type-only schema (no constraints).
	{"optionalPathLike", "query", schemaWant{hasSchema: true}},
}

// TestOpenAPIParamSchemaExtraction verifies schema extraction for OpenAPI 3.x
// parameters across formats, patterns, numeric bounds, enums, and requiredness,
// for every fixture version (3.0.3, 3.1, 3.2).
func TestOpenAPIParamSchemaExtraction(t *testing.T) {
	for _, spec := range openapiVersionFixtures {
		t.Run(spec, func(t *testing.T) {
			ctx := context.Background()
			doc, err := LoadSpec(ctx, spec)
			if err != nil {
				t.Fatalf("failed to load spec: %v", err)
			}

			for _, tt := range sharedOpenAPIMatrix {
				t.Run(tt.param, func(t *testing.T) {
					p := findParam(t, doc, "", "", tt.in, tt.param)
					checkSchema(t, tt.param, p.Schema, tt.want)
				})
			}
		})
	}
}

// sharedOpenAPIRequiredness is the requiredness expectation table shared by
// all OpenAPI 3.x fixture versions.
var sharedOpenAPIRequiredness = []struct {
	param        string
	in           string
	wantRequired bool
}{
	{"widgetId", "path", true},           // explicitly required
	{"requiredFilter", "query", true},    // explicitly required
	{"filter", "query", false},           // optional
	{"noSchema", "query", false},         // optional, no schema
	{"session", "cookie", false},         // optional cookie
	{"optionalPathLike", "query", false}, // optional
}

// TestOpenAPIParamRequiredness verifies required flags for OpenAPI parameters:
// path params are implicitly required, explicit required is honored, and
// absence means optional. Runs against every fixture version.
func TestOpenAPIParamRequiredness(t *testing.T) {
	for _, spec := range openapiVersionFixtures {
		t.Run(spec, func(t *testing.T) {
			ctx := context.Background()
			doc, err := LoadSpec(ctx, spec)
			if err != nil {
				t.Fatalf("failed to load spec: %v", err)
			}

			for _, tt := range sharedOpenAPIRequiredness {
				t.Run(tt.param, func(t *testing.T) {
					p := findParam(t, doc, "", "", tt.in, tt.param)
					if p.Required != tt.wantRequired {
						t.Errorf("param %q required = %v, want %v", tt.param, p.Required, tt.wantRequired)
					}
					if p.In != tt.in {
						t.Errorf("param %q in = %q, want %q", tt.param, p.In, tt.in)
					}
				})
			}
		})
	}
}

// TestSwaggerParamSchemaExtraction verifies extraction for Swagger 2.0
// parameter-level type/format/enum (no schema blocks).
func TestSwaggerParamSchemaExtraction(t *testing.T) {
	ctx := context.Background()
	doc, err := LoadSpec(ctx, filepath.Join("..", "..", "testdata", "fixture-param-schemas", "swagger.yaml"))
	if err != nil {
		t.Fatalf("failed to load spec: %v", err)
	}

	tests := []struct {
		param string
		in    string
		want  schemaWant
		// Swagger-specific: type is captured in JSONType.
		wantJSONType string
	}{
		{"itemId", "path", schemaWant{hasSchema: true, format: "int64"}, "integer"},
		{"status", "query", schemaWant{hasSchema: true, enum: []string{"available", "pending", "sold"}}, "string"},
		{"count", "query", schemaWant{hasSchema: true, format: "int32"}, "integer"},
		{"active", "query", schemaWant{hasSchema: true}, "boolean"},
		{"X-Trace", "header", schemaWant{hasSchema: true}, "string"},
		{"tags", "query", schemaWant{hasSchema: true, isArray: true}, "array"},
		{"ratio", "query", schemaWant{hasSchema: true, format: "double"}, "number"},
		{"label", "query", schemaWant{hasSchema: true}, "string"},
	}

	for _, tt := range tests {
		t.Run(tt.param, func(t *testing.T) {
			p := findParam(t, doc, "", "", tt.in, tt.param)
			checkSchema(t, tt.param, p.Schema, tt.want)
			if p.Schema == nil {
				t.Fatalf("param %q: expected non-nil schema", tt.param)
			}
			if p.Schema.JSONType != tt.wantJSONType {
				t.Errorf("param %q: JSONType = %q, want %q", tt.param, p.Schema.JSONType, tt.wantJSONType)
			}
		})
	}
}

// TestSwaggerPathParamImplicitlyRequired verifies that Swagger 2.0 path
// parameters are treated as required even when `required` is omitted.
func TestSwaggerPathParamImplicitlyRequired(t *testing.T) {
	ctx := context.Background()
	doc, err := LoadSpec(ctx, filepath.Join("..", "..", "testdata", "fixture-param-schemas", "swagger.yaml"))
	if err != nil {
		t.Fatalf("failed to load spec: %v", err)
	}

	p := findParam(t, doc, "", "", "path", "itemId")
	if !p.Required {
		t.Error("path param itemId should be implicitly required")
	}
}

// TestDetectFormat verifies DetectFormat recognizes the fixture specs.
func TestDetectFormat(t *testing.T) {
	tests := []struct {
		name     string
		specFile string
		want     string
	}{
		{"Swagger 2.0 YAML", "../../testdata/fixture-swagger-2.0/swagger.yaml", "swagger"},
		{"OpenAPI 3.0 YAML", "../../testdata/fixture-openapi-3.0/openapi.yaml", "openapi"},
		{"OpenAPI 3.1 YAML", "../../testdata/fixture-openapi-3.1/openapi.yaml", "openapi"},
		{"OpenAPI 3.2 YAML", "../../testdata/fixture-openapi-3.2/openapi.yaml", "openapi"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := DetectFormat(tt.specFile)
			if err != nil {
				t.Fatalf("DetectFormat(%q) error: %v", tt.specFile, err)
			}
			if got != tt.want {
				t.Errorf("DetectFormat(%q) = %q, want %q", tt.specFile, got, tt.want)
			}
		})
	}
}

// TestDetectFormatEdgeCases covers DetectFormat error paths and JSON detection.
func TestDetectFormatEdgeCases(t *testing.T) {
	dir := t.TempDir()

	write := func(name, content string) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}

	tests := []struct {
		name    string
		content string
		want    string
		wantErr bool
	}{
		{"empty file", "", "unknown", true},
		{"unrecognized YAML", "foo: bar\nbaz: qux\n", "unknown", true},
		{"JSON openapi", `{"openapi": "3.0.0", "info": {}, "paths": {}}`, "openapi", false},
		{"JSON swagger", `{"swagger": "2.0", "info": {}, "paths": {}}`, "swagger", false},
		{"JSON unrecognized", `{"foo": 1}`, "unknown", true},
		{"YAML openapi with leading comment", "# comment\nopenapi: 3.0.0\ninfo:\n  title: t\n", "openapi", false},
		{"YAML openapi key not first", "info:\n  title: t\nopenapi: 3.0.0\n", "openapi", false},
		{"YAML openapi nested is not top-level", "foo:\n  openapi: 3.0.0\n", "unknown", true},
		{"YAML quoted openapi key", "\"openapi\": 3.0.0\n", "openapi", false},
		{"YAML sequence root", "- a\n- b\n", "unknown", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := write(strings.ReplaceAll(tt.name, " ", "-")+".yaml", tt.content)
			got, err := DetectFormat(p)
			if tt.wantErr {
				if err == nil {
					t.Errorf("DetectFormat(%q) = %q, want error", tt.name, got)
				}
				return
			}
			if err != nil {
				t.Errorf("DetectFormat(%q) unexpected error: %v", tt.name, err)
			}
			if got != tt.want {
				t.Errorf("DetectFormat(%q) = %q, want %q", tt.name, got, tt.want)
			}
		})
	}
}

// TestLoadSpecMissingFile verifies LoadSpec returns an error for a missing file.
func TestLoadSpecMissingFile(t *testing.T) {
	ctx := context.Background()
	if _, err := LoadSpec(ctx, filepath.Join(t.TempDir(), "nope.yaml")); err == nil {
		t.Error("expected error loading missing spec file")
	}
}

// TestDefinitionName verifies extraction of definition names from JSON pointers.
func TestDefinitionName(t *testing.T) {
	tests := []struct {
		ref  string
		want string
	}{
		{ref: "#/definitions/PetInput", want: "PetInput"},
		{ref: "#/components/schemas/Pet", want: ""},
		{ref: "", want: ""},
		{ref: "https://example.com/spec.yaml#/definitions/X", want: ""},
	}
	for _, tt := range tests {
		if got := definitionName(tt.ref); got != tt.want {
			t.Errorf("definitionName(%q) = %q, want %q", tt.ref, got, tt.want)
		}
	}
}

// TestOpenAPI31SpecificSchemaFeatures verifies that 3.1-specific JSON Schema
// constructs (type arrays, examples, numeric exclusive bounds) load without
// error and don't corrupt extraction of the shared matrix.
func TestOpenAPI31SpecificSchemaFeatures(t *testing.T) {
	const spec = "../../testdata/fixture-param-schemas/openapi-3.1.yaml"

	ctx := context.Background()
	doc, err := LoadSpec(ctx, spec)
	if err != nil {
		t.Fatalf("failed to load 3.1 spec: %v", err)
	}

	// type: [string, "null"]: SchemaInfo does not capture type, so the
	// schema is present but otherwise empty.
	p := findParam(t, doc, "", "", "query", "nullableStr")
	if p.Schema == nil {
		t.Fatal("nullableStr: expected non-nil schema")
	}
	if p.Schema.Format != "" || p.Schema.Pattern != "" || p.Schema.MinMax != nil || len(p.Schema.Enum) > 0 {
		t.Errorf("nullableStr: unexpected schema contents: %+v", p.Schema)
	}

	// Numeric exclusiveMinimum/Maximum are not surfaced by SchemaInfo.
	p = findParam(t, doc, "", "", "query", "exclusiveNum")
	if p.Schema == nil {
		t.Fatal("exclusiveNum: expected non-nil schema")
	}
	if p.Schema.MinMax != nil {
		t.Errorf("exclusiveNum: expected no bounds in SchemaInfo, got %+v", p.Schema.MinMax)
	}

	// The shared matrix must still hold for 3.1.
	for _, tt := range sharedOpenAPIMatrix {
		t.Run(tt.param, func(t *testing.T) {
			p := findParam(t, doc, "", "", tt.in, tt.param)
			checkSchema(t, tt.param, p.Schema, tt.want)
		})
	}
}

// TestDetectFormatOpenAPIVersions verifies DetectFormat recognizes all three
// OpenAPI 3.x fixture versions.
func TestDetectFormatOpenAPIVersions(t *testing.T) {
	tests := []struct {
		spec string
		want string
	}{
		{"../../testdata/fixture-param-schemas/openapi.yaml", "openapi"},
		{"../../testdata/fixture-param-schemas/openapi-3.1.yaml", "openapi"},
		{"../../testdata/fixture-param-schemas/openapi-3.2.yaml", "openapi"},
		{"../../testdata/fixture-param-schemas/swagger.yaml", "swagger"},
	}

	for _, tt := range tests {
		t.Run(tt.spec, func(t *testing.T) {
			got, err := DetectFormat(tt.spec)
			if err != nil {
				t.Fatalf("DetectFormat(%q) error: %v", tt.spec, err)
			}
			if got != tt.want {
				t.Errorf("DetectFormat(%q) = %q, want %q", tt.spec, got, tt.want)
			}
		})
	}
}

// TestLoadSpecSwagger verifies LoadSpec parses a Swagger 2.0 fixture.
// TestRefParamsOpenAPI verifies that parameters declared once in
// components.parameters and referenced via $ref are resolved and collected
// (the GitHub OpenAPI description declares all of its parameters this way).
func TestRefParamsOpenAPI(t *testing.T) {
	ctx := context.Background()
	doc, err := LoadSpec(ctx, "../../testdata/fixture-ref-params/openapi.yaml")
	if err != nil {
		t.Fatalf("failed to load spec: %v", err)
	}

	// The $ref'd path parameters must be present and implicitly/explicitly
	// required, and the $ref'd query parameter must be found.
	owner := findParam(t, doc, "", "", "path", "owner")
	if !owner.Required {
		t.Error("path param owner should be required")
	}
	repo := findParam(t, doc, "", "", "path", "repo")
	if !repo.Required {
		t.Error("path param repo should be required")
	}
	page := findParam(t, doc, "", "", "query", "page")
	if page.Schema == nil || page.Schema.MinMax == nil || page.Schema.MinMax.Min != 1 {
		t.Errorf("query param page: expected schema with minimum 1, got %+v", page.Schema)
	}

	// Path parameters must be ordered by their appearance in the path.
	ordered := PathParamOrder("/repos/{owner}/{repo}/actions/workflows/{workflowId}/runs", doc.PathItems()[0].Parameters["path"])
	var names []string
	for _, p := range ordered {
		names = append(names, p.Name)
	}
	want := []string{"owner", "repo", "workflowId"}
	if len(names) != len(want) {
		t.Fatalf("path param order = %v, want %v", names, want)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Fatalf("path param order = %v, want %v", names, want)
		}
	}
}

// TestRefParamsSwagger verifies that Swagger 2.0 parameters declared in the
// top-level parameters object and referenced via $ref are resolved.
func TestRefParamsSwagger(t *testing.T) {
	ctx := context.Background()
	doc, err := LoadSpec(ctx, "../../testdata/fixture-ref-params/swagger.yaml")
	if err != nil {
		t.Fatalf("failed to load spec: %v", err)
	}

	page := findParam(t, doc, "", "", "query", "page")
	if page.Schema == nil || page.Schema.JSONType != "integer" {
		t.Errorf("query param page: expected integer schema, got %+v", page.Schema)
	}
}

func TestLoadSpecSwagger(t *testing.T) {
	ctx := context.Background()
	doc, err := LoadSpec(ctx, "../../testdata/fixture-swagger-2.0/swagger.yaml")
	if err != nil {
		t.Fatalf("failed to load swagger spec: %v", err)
	}
	if doc.Kind() != "swagger" {
		t.Errorf("expected kind 'swagger', got %q", doc.Kind())
	}

	pathItems := doc.PathItems()
	if len(pathItems) == 0 {
		t.Fatal("expected at least one path item in swagger spec")
	}

	foundPaths := make(map[string]bool)
	for _, pi := range pathItems {
		foundPaths[pi.Path] = true
		t.Logf("  swagger path: %s -> %d params", pi.Path, len(pi.Parameters))
	}

	expectedPaths := []string{"/pets/{petId}", "/pets", "/pets/{petId}/tags/{tagId}", "/users/{userId}/settings"}
	for _, p := range expectedPaths {
		if !foundPaths[p] {
			t.Errorf("expected path %q not found in swagger spec", p)
		}
	}
}

// TestLoadSpecOpenAPI verifies LoadSpec parses an OpenAPI 3.0 fixture.
func TestLoadSpecOpenAPI(t *testing.T) {
	ctx := context.Background()
	doc, err := LoadSpec(ctx, "../../testdata/fixture-openapi-3.0/openapi.yaml")
	if err != nil {
		t.Fatalf("failed to load OpenAPI spec: %v", err)
	}
	if doc.Kind() != "openapi" {
		t.Errorf("expected kind 'openapi', got %q", doc.Kind())
	}

	pathItems := doc.PathItems()
	if len(pathItems) == 0 {
		t.Fatal("expected at least one path item in OpenAPI spec")
	}

	foundPaths := make(map[string]bool)
	for _, pi := range pathItems {
		foundPaths[pi.Path] = true
		t.Logf("  openapi path: %s -> %d ops", pi.Path, len(pi.Parameters))
	}

	expectedPaths := []string{"/books/{bookId}", "/books", "/authors/{authorId}/books/{genre}", "/reviews/{reviewId}"}
	for _, p := range expectedPaths {
		if !foundPaths[p] {
			t.Errorf("expected path %q not found in OpenAPI spec", p)
		}
	}
}

func BenchmarkLoadSpecSwagger(b *testing.B) {
	ctx := context.Background()
	for i := 0; i < b.N; i++ {
		doc, err := LoadSpec(ctx, "../../testdata/fixture-swagger-2.0/swagger.yaml")
		if err != nil {
			b.Fatal(err)
		}
		_ = doc.PathItems()
	}
}

func BenchmarkLoadSpecOpenAPI(b *testing.B) {
	ctx := context.Background()
	for i := 0; i < b.N; i++ {
		doc, err := LoadSpec(ctx, "../../testdata/fixture-openapi-3.2/openapi.yaml")
		if err != nil {
			b.Fatal(err)
		}
		_ = doc.PathItems()
	}
}

// TestDedupeParamsAcrossLocations verifies that parameter deduping keys on
// location + name: the same name repeated in one location collapses to a
// single param, while the same name in different locations both survive.
func TestDedupeParamsAcrossLocations(t *testing.T) {
	doc, err := LoadSpec(context.Background(), "../../testdata/fixture-dedupe-params/openapi.yaml")
	if err != nil {
		t.Fatalf("failed to load spec: %v", err)
	}

	counts := make(map[string]int)
	for _, pi := range doc.PathItems() {
		for in, params := range pi.Parameters {
			for _, p := range params {
				counts[in+"/"+p.Name]++
			}
		}
	}

	if got := counts["query/shared"]; got != 1 {
		t.Errorf("query/shared appears %d times, want 1 (same location collapses)", got)
	}
	if got := counts["header/dual"]; got != 1 {
		t.Errorf("header/dual appears %d times, want 1", got)
	}
	if got := counts["query/dual"]; got != 1 {
		t.Errorf("query/dual appears %d times, want 1 (different location survives)", got)
	}
}

// TestSwaggerPathItemRefResolution verifies that Swagger 2.0 path items
// referenced by local JSON pointer ($ref: '#/paths/...') are resolved and
// deduped against their targets, while unresolvable references are skipped.
func TestSwaggerPathItemRefResolution(t *testing.T) {
	doc, err := LoadSpec(context.Background(), "../../testdata/fixture-swagger-path-refs/swagger.yaml")
	if err != nil {
		t.Fatalf("failed to load spec: %v", err)
	}

	var paths []string
	for _, pi := range doc.PathItems() {
		paths = append(paths, pi.Path)
	}

	// The alias and chained alias resolve to the real path item and dedupe
	// against it; the bad ref is skipped. Exactly one path item remains.
	if len(paths) != 1 {
		t.Fatalf("got %d path items (%v), want exactly 1 (the resolved target)", len(paths), paths)
	}
	if paths[0] != "/widgets/{widgetId}" {
		t.Errorf("resolved path = %q, want %q", paths[0], "/widgets/{widgetId}")
	}
}
