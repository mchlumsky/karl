package spec

import "github.com/mchlumsky/karl/internal/body"

// SpecDoc is an interface that abstracts over both OpenAPI 3.x and Swagger 2.0 documents.
type SpecDoc interface {
	Kind() string
	PathItems() []PathItem
	// BaseURL returns the server base URL declared by the spec (possibly empty).
	BaseURL() string
}

// PathItem represents a single path in the spec with its operations and parameters.
type PathItem struct {
	Path       string
	Method     string
	Operation  Operation
	Parameters map[string][]Param
}

// Param represents a single parameter of a specific kind.
type Param struct {
	Name     string
	In       string // "path", "query", "header", "cookie"
	Required bool
	Desc     string
	Schema   *SchemaInfo
}

// SchemaInfo holds the type information for a parameter's schema.
type SchemaInfo struct {
	JSONType string
	Format   string
	Pattern  string
	MinMax   *MinMaxInfo
	Enum     []string
	// IsArray reports whether the schema declares type: array. Array-typed
	// query parameters get a repeatable flag, sent as repeated query keys.
	IsArray bool
}

// MinMaxInfo holds the numeric bounds declared by a parameter's schema.
type MinMaxInfo struct {
	Min, Max float64
}

// Operation holds metadata about an API operation.
type Operation struct {
	OperationID string
	Summary     string
	Tags        []string
	Description string
	Body        *body.RequestBody
}
