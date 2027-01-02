// Package nametpl renders the command names karl generates from Go templates
// declared in the configuration (see karl/internal/config). Templates see
// build-time data about an operation only: the operationId, HTTP method, path
// template, tags, and parameter names. Runtime values (flag values, positional
// arguments) are not available, because cobra resolves a command by name before
// it parses flags and arguments.
package nametpl

import (
	"bytes"
	"strings"
	"text/template"
)

// Data is the data a command name template executes against. Every field is
// known when karl builds the command tree; none depends on values the user
// supplies at runtime.
type Data struct {
	// APIName is the name the API is declared under in the configuration.
	APIName string
	// OperationID is the operation's operationId as declared in the spec
	// (empty when the spec declares none).
	OperationID string
	// Method is the operation's HTTP method, uppercased (e.g. "GET").
	Method string
	// Path is the operation's path template (e.g. "/pets/{petId}").
	Path string
	// Tags lists the operation's tags, in declaration order.
	Tags []string
	// PathParams lists the path parameter names, ordered by appearance in
	// the path.
	PathParams []string
	// QueryParams lists the query parameter names, in declaration order.
	QueryParams []string
	// HeaderParams lists the header parameter names, in declaration order.
	HeaderParams []string
	// CookieParams lists the cookie parameter names, in declaration order.
	CookieParams []string
}

// funcs returns the helper functions available to command name templates.
var funcs = template.FuncMap{
	"kebab": ToKebabCase,
	"lower": strings.ToLower,
	"upper": strings.ToUpper,
	"join":  Join,
}

// Parse compiles a command name template. It returns an error when the
// template text is syntactically invalid.
func Parse(text string) (*template.Template, error) {
	return template.New("command-name").Funcs(funcs).Parse(text)
}

// Render executes a parsed template against data and returns the rendered
// command name. It returns an error when execution fails (e.g. the template
// references a field that does not exist). Validating the rendered name (a
// single token, non-empty) is the caller's job; see karl/internal/commands.
func Render(tmpl *template.Template, data Data) (string, error) {
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, data); err != nil {
		return "", err
	}
	return buf.String(), nil
}

// Join joins a template's slice argument with a separator, so templates can
// write `{{ join .Tags "-" }}`.
func Join(elems []string, sep string) string {
	return strings.Join(elems, sep)
}

// ToKebabCase converts a camelCase or PascalCase string to kebab-case,
// properly handling consecutive capital letters as a single word (e.g., "petID"
// → "pet-id").
func ToKebabCase(s string) string {
	var result strings.Builder
	runes := []rune(s)

	for i, r := range runes {
		if r >= 'A' && r <= 'Z' {
			lowercased := r + ('a' - 'A')

			// Prepend dash if: (1) first char or (2) preceded by lowercase or (3) followed by lowercase but prev was uppercase
			addDash := false
			if i == 0 {
				// First char is uppercase → just lowercase it, no leading dash
				result.WriteRune(lowercased)
				continue
			}
			prev := runes[i-1]
			if i+1 < len(runes) {
				next := runes[i+1]
				if prev >= 'a' && prev <= 'z' {
					// lowercase → UPPERCASE transition: "getUserProfile" → "get-UserProfile..."
					addDash = true
				} else if prev >= 'A' && prev <= 'Z' && next >= 'a' && next <= 'z' {
					// UPPERCASE → uppercase → lowercase: "petID" → the last 'D' before 'i' needs a dash
					addDash = true
				}
			} else if prev >= 'a' && prev <= 'z' {
				// last char: lowercase → uppercase = transition
				addDash = true
			}

			if addDash {
				result.WriteRune('-')
			}
			result.WriteRune(lowercased)
		} else {
			result.WriteRune(r)
		}
	}

	return result.String()
}
