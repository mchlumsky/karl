package commands

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"karl/internal/body"
	"karl/internal/config"
	"karl/internal/httpclient"
	"karl/internal/inject"
	"karl/internal/logging"
	"karl/internal/spec"
)

// Options carries the per-API settings that apply to every command karl
// generates for the selected API (see karl/internal/config).
type Options struct {
	// BaseURL overrides the base URL derived from the spec's servers or
	// host ("": use the spec's own). The KARL_BASE_URL environment variable
	// takes precedence over it.
	BaseURL string
	// Inject lists the rules whose command output becomes the value of a
	// request header (e.g. a bearer token). Explicit --h-* flags take
	// precedence over injected header values.
	Inject []config.InjectRule
}

// CreateCommands builds a cobra.Command for each operation in the spec.
func CreateCommands(doc spec.SpecDoc, opts Options) ([]*cobra.Command, error) {
	var cmds []*cobra.Command

	for _, pi := range doc.PathItems() {
		cmdName := commandName(pi)
		if cmdName == "" {
			continue
		}

		var pathParams []spec.Param
		if pp, ok := pi.Parameters["path"]; ok {
			pathParams = spec.PathParamOrder(pi.Path, pp)
		}

		var usage string
		hasFlags := len(pi.Parameters["header"]) > 0 || len(pi.Parameters["query"]) > 0 || len(pi.Parameters["cookie"]) > 0
		if len(pathParams) > 0 {
			parts := make([]string, len(pathParams))
			for i, p := range pathParams {
				parts[i] = fmt.Sprintf("{%s}", p.Name)
			}
			if hasFlags {
				usage = "[flags] " + strings.Join(parts, " ")
			} else {
				usage = strings.Join(parts, " ")
			}
		} else if hasFlags {
			usage = "[flags]"
		}

		desc := pi.Operation.Summary
		if desc == "" {
			desc = pi.Operation.Description
		}
		if desc == "" {
			desc = fmt.Sprintf("%s %s", pi.Method, pi.Path)
			if len(pi.Operation.Tags) > 0 {
				desc += fmt.Sprintf(" [%s]", strings.Join(pi.Operation.Tags, "/"))
			}
		}

		use := cmdName
		if usage != "" {
			use = cmdName + " " + usage
		}

		// Map generated flag names back to the original parameter names so that
		// real requests use the names from the spec (e.g. "X-Api-Key"), not the
		// lowercased/sanitized flag names.
		headerOrigins := flagOriginMap(pi.Parameters["header"], "h-")
		queryOrigins := flagOriginMap(pi.Parameters["query"], "q-")
		cookieOrigins := flagOriginMap(pi.Parameters["cookie"], "c-")

		cmd := &cobra.Command{
			Use:                   use,
			DisableFlagsInUseLine: true,
			// Don't print the command's usage when RunE fails (e.g. the API
			// responded with an error status); the error message is printed.
			SilenceUsage: true,
			Short:        desc,
			Args: func(cmd *cobra.Command, args []string) error {
				pathParams := getOrderedPathParams(pi.Path, pi.Parameters)
				if len(args) != len(pathParams) {
					return fmt.Errorf("expected %d positional argument(s) for path parameters (%s), got %d",
						len(pathParams), formatPathPlaceholders(pi.Path), len(args))
				}
				return nil
			},
			RunE: func(cmd *cobra.Command, args []string) error {
				// Build the request path with path params replaced (URL-escaped)
				requestPath := pi.Path
				idx := 0
				for _, pp := range getOrderedPathParams(pi.Path, pi.Parameters) {
					placeholder := fmt.Sprintf("{%s}", pp.Name)
					if idx < len(args) {
						requestPath = strings.Replace(requestPath, placeholder, url.PathEscape(args[idx]), 1)
						idx++
					} else if pp.Required {
						return fmt.Errorf("missing required path parameter: %s", pp.Name)
					}
				}

				// Collect flags, keyed by the original parameter names
				headerFlags := make(map[string]string)
				queryFlags := make(map[string]string)
				cookieFlags := make(map[string]string)

				cmd.Flags().Visit(func(flag *pflag.Flag) {
					val := flag.Value.String()
					if orig, ok := headerOrigins[flag.Name]; ok {
						headerFlags[orig] = val
					} else if orig, ok := queryOrigins[flag.Name]; ok {
						queryFlags[orig] = val
					} else if orig, ok := cookieOrigins[flag.Name]; ok {
						cookieFlags[orig] = val
					}
				})

				if httpclient.SupportsExecution(pi.Method) {
					if err := applyInjectedHeaders(headerFlags, opts.Inject); err != nil {
						return err
					}
					sensitive := sensitiveHeaderNames(opts.Inject)
					baseURL, err := httpclient.ResolveBaseURL(doc, opts.BaseURL)
					if err != nil {
						return err
					}
					fullURL := httpclient.JoinURL(baseURL, requestPath)

					var bodyBytes []byte
					contentType := ""
					switch {
					case pi.Method == http.MethodPut, pi.Method == http.MethodPatch:
						// PUT/PATCH flow: fetch the current representation of the
						// resource with a GET request, open it in $EDITOR, and send
						// the saved body as the request body.
						bodyBytes, contentType, err = fetchEditBody(pi, fullURL, headerFlags, cookieFlags, sensitive)
						if err != nil {
							return err
						}
					case pi.Method == http.MethodPost && pi.Operation.Body != nil:
						// Open $EDITOR pre-populated with an example request body;
						// the saved content is converted to the media type the
						// spec declares (YAML and JSON types are converted from
						// the editor's YAML; anything else is sent verbatim).
						edited, err := body.EditRequestBody(pi.Operation.Body)
						if err != nil {
							return err
						}
						bodyBytes, err = body.EncodeRequestBody(edited, pi.Operation.Body.MediaType)
						if err != nil {
							return err
						}
						contentType = pi.Operation.Body.MediaType
					}

					logging.Infof("=== %s %s ===\n", pi.Method, fullURL)
					return httpclient.PerformRequest(pi.Method, fullURL, headerFlags, queryFlags, cookieFlags, sensitive, bodyBytes, contentType)
				}

				logging.Infof("=== %s %s ===\n", pi.Method, requestPath)
				logging.Infof("Operation: %s\n", pi.Operation.OperationID)
				if len(pi.Operation.Tags) > 0 {
					logging.Infof("Tags: %s\n", strings.Join(pi.Operation.Tags, ", "))
				}
				logging.Infof("\n--- Headers ---\n")
				for k, v := range headerFlags {
					logging.Infof("  %s: %s\n", k, v)
				}
				if len(cookieFlags) > 0 {
					logging.Infof("\n--- Cookies ---\n")
					for k, v := range cookieFlags {
						logging.Infof("  %s: %s\n", k, v)
					}
				}
				logging.Infof("\n--- Query Params ---\n")
				for k, v := range queryFlags {
					logging.Infof("  %s: %s\n", k, v)
				}
				if len(pathParams) > 0 {
					logging.Infof("\n--- Path Parameters ---\n")
					for i, pp := range pathParams {
						if i < len(args) {
							logging.Infof("  %s: %s\n", pp.Name, args[i])
						}
					}
				}

				return nil
			},
		}

		// Add --h-* flags for header parameters
		for _, p := range pi.Parameters["header"] {
			flagName := "h-" + strings.ToLower(sanitizeFlagName(p.Name))
			defaultVal := ""
			if p.Schema != nil && len(p.Schema.Enum) > 0 {
				defaultVal = p.Schema.Enum[0]
			}
			cmd.Flags().String(flagName, defaultVal, p.Desc)
			_ = p.Required
		}

		// Add --q-* flags for query parameters
		for _, p := range pi.Parameters["query"] {
			flagName := "q-" + strings.ToLower(sanitizeFlagName(p.Name))
			defaultVal := ""
			if p.Schema != nil && len(p.Schema.Enum) > 0 {
				defaultVal = p.Schema.Enum[0]
			}
			cmd.Flags().String(flagName, defaultVal, p.Desc)
			_ = p.Required
		}

		// Add --c-* flags for cookie parameters
		for _, p := range pi.Parameters["cookie"] {
			flagName := "c-" + strings.ToLower(sanitizeFlagName(p.Name))
			defaultVal := ""
			if p.Schema != nil && len(p.Schema.Enum) > 0 {
				defaultVal = p.Schema.Enum[0]
			}
			cmd.Flags().String(flagName, defaultVal, p.Desc)
			_ = p.Required
		}

		// Set path params as positional
		for range getOrderedPathParams(pi.Path, pi.Parameters) {
			// Handled via Args function and RunE
		}

		cmds = append(cmds, cmd)
	}

	return cmds, nil
}

func getOrderedPathParams(path string, params map[string][]spec.Param) []spec.Param {
	if pp, ok := params["path"]; ok {
		return spec.PathParamOrder(path, pp)
	}
	return nil
}

// applyInjectedHeaders runs each rule's command and merges its output into
// headerFlags as the value of the rule's header. An explicit --h-* flag value
// wins: a header the caller set on the command line is never overwritten by
// command output.
func applyInjectedHeaders(headerFlags map[string]string, rules []config.InjectRule) error {
	for _, rule := range rules {
		out, err := inject.Run(context.Background(), rule.Command, inject.DefaultTimeout)
		if err != nil {
			return fmt.Errorf("injecting header %q: %w", rule.Name, err)
		}
		if strings.ContainsAny(out, "\r\n") {
			return fmt.Errorf("command output for header %q contains a newline", rule.Name)
		}
		if !hasHeaderFold(headerFlags, rule.Name) {
			headerFlags[rule.Name] = out
		}
	}
	return nil
}

// sensitiveHeaderNames returns the set of header names that the inject rules
// declare sensitive, canonicalized the way net/http stores header names so
// lookups are case-insensitive.
func sensitiveHeaderNames(rules []config.InjectRule) map[string]bool {
	sensitive := make(map[string]bool)
	for _, rule := range rules {
		if rule.Sensitive {
			sensitive[http.CanonicalHeaderKey(rule.Name)] = true
		}
	}
	return sensitive
}

// hasHeaderFold reports whether the map already holds a value for the header
// name, comparing header names case-insensitively (as HTTP does).
func hasHeaderFold(m map[string]string, name string) bool {
	if _, ok := m[name]; ok {
		return true
	}
	for k := range m {
		if strings.EqualFold(k, name) {
			return true
		}
	}
	return false
}

// fetchEditBody prepares the body for a PUT or PATCH operation: it fetches the
// current representation of the resource with a GET request, presents it in
// $EDITOR, and returns the saved bytes converted to the media type to send
// (YAML or JSON types are converted; anything else is sent verbatim). If the GET
// fails (e.g. the resource does not exist yet), it falls back to an example body
// generated from the spec, if the operation declares one.
func fetchEditBody(pi spec.PathItem, fullURL string, headerFlags, cookieFlags map[string]string, sensitive map[string]bool) ([]byte, string, error) {
	// The media type to send: the spec-declared one when present.
	sendType := ""
	if pi.Operation.Body != nil {
		sendType = pi.Operation.Body.MediaType
	}

	prefill, responseContentType, err := httpclient.FetchResource(fullURL, headerFlags, cookieFlags, sensitive)
	if err != nil {
		logging.Warnf("warning: could not fetch current resource (%v)\n", err)
		// Fall back to an example body generated from the spec, if the
		// operation declares a request body.
		if pi.Operation.Body != nil {
			prefill = body.ExampleBody(pi.Operation.Body)
		}
	}

	// When the spec declares no media type, send with the type the server
	// reported for the fetched resource, and JSON when there is none.
	if sendType == "" {
		sendType = responseContentType
	}
	if sendType == "" {
		sendType = "application/json"
	}

	edited, err := body.EditRawBody(prefill, sendType)
	if err != nil {
		return nil, "", err
	}

	bodyBytes, err := body.EncodeRequestBody(edited, sendType)
	if err != nil {
		return nil, "", err
	}
	return bodyBytes, sendType, nil
}

// flagOriginMap maps generated flag names (e.g. "h-x-api-key") back to the
// original parameter names declared in the spec (e.g. "X-Api-Key").
func flagOriginMap(params []spec.Param, prefix string) map[string]string {
	m := make(map[string]string, len(params))
	for _, p := range params {
		m[prefix+strings.ToLower(sanitizeFlagName(p.Name))] = p.Name
	}
	return m
}

// formatPathPlaceholders returns a human-readable representation of path placeholders.
func formatPathPlaceholders(path string) string {
	var result strings.Builder
	for _, ch := range path {
		if ch == '{' || ch == '}' || ch == '/' {
			result.WriteRune(ch)
		}
	}
	return result.String()
}

// commandName determines the command name for an operation.
func commandName(pi spec.PathItem) string {
	// Priority 1: use operationId (converted to kebab-case)
	if pi.Operation.OperationID != "" {
		return toKebabCase(pi.Operation.OperationID)
	}

	// Priority 2: build from method + path
	pathPart := strings.Trim(pi.Path, "/")
	pathPart = strings.ReplaceAll(pathPart, "/", "-")

	// Collect tags for disambiguation
	if len(pi.Operation.Tags) > 0 {
		tagPart := pi.Operation.Tags[0]
		return fmt.Sprintf("%s-%s-%s", tagPart, strings.ToLower(pi.Method), pathPart)
	}

	return fmt.Sprintf("%s-%s", strings.ToLower(pi.Method), strings.ToLower(pathPart))
}

// toKebabCase converts a camelCase or PascalCase string to kebab-case,
// properly handling consecutive capital letters as a single word (e.g., "petID" → "pet-id").
func toKebabCase(s string) string {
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

// sanitizeFlagName ensures a parameter name is safe for use as a flag name.
func sanitizeFlagName(name string) string {
	var result strings.Builder
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' {
			result.WriteRune(r)
		} else if r == '_' {
			result.WriteRune('-')
		}
	}
	return result.String()
}
