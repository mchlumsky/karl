package commands

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/mchlumsky/karl/internal/body"
	"github.com/mchlumsky/karl/internal/config"
	"github.com/mchlumsky/karl/internal/httpclient"
	"github.com/mchlumsky/karl/internal/inject"
	"github.com/mchlumsky/karl/internal/logging"
	"github.com/mchlumsky/karl/internal/nametpl"
	"github.com/mchlumsky/karl/internal/spec"
	"github.com/mchlumsky/karl/internal/validate"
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
	// APIName is the name the selected API is declared under in the
	// configuration. It is available to command name templates as .APIName.
	APIName string
	// CommandTemplate is the Go template rendered as the command name of
	// every operation of the selected API (see karl/internal/nametpl). When
	// empty, names are derived from the operationId as before.
	CommandTemplate string
	// CommandOverrides maps an operationId to a command name template that
	// wins over CommandTemplate for the matching operation.
	CommandOverrides map[string]string
}

// CreateCommands builds a cobra.Command for each operation in the spec.
func CreateCommands(doc spec.SpecDoc, opts Options) ([]*cobra.Command, error) {
	var cmds []*cobra.Command
	seenCmdNames := make(map[string]bool)

	for _, pi := range doc.PathItems() {
		cmdName, err := resolveCommandName(opts, pi)
		if err != nil {
			return nil, err
		}
		if cmdName == "" {
			continue
		}
		cmdName = uniqueCommandName(seenCmdNames, cmdName)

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

		// Precompute the flag name for every parameter once, so flag
		// registration, the origin map, and validation all agree — including
		// when parameter names collide and get numeric suffixes.
		flagNames := make(map[string][]string, len(flagLocations))
		for _, loc := range flagLocations {
			flagNames[loc.in] = uniqueFlagNames(pi.Parameters[loc.in], loc.prefix)
		}

		// Map generated flag names back to the original parameter names so that
		// real requests use the names from the spec (e.g. "X-Api-Key"), not the
		// lowercased/sanitized flag names.
		headerOrigins := flagOriginMap(pi.Parameters["header"], flagNames["header"])
		queryOrigins := flagOriginMap(pi.Parameters["query"], flagNames["query"])
		cookieOrigins := flagOriginMap(pi.Parameters["cookie"], flagNames["cookie"])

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
						len(pathParams), formatPathPlaceholders(pathParams), len(args))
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
				queryFlags := make(map[string][]string)
				cookieFlags := make(map[string]string)

				cmd.Flags().Visit(func(flag *pflag.Flag) {
					if flag.Value.Type() == "stringArray" {
						// Repeatable flag for an array-typed query parameter:
						// collect every occurrence as a separate value.
						vals, err := cmd.Flags().GetStringArray(flag.Name)
						if err == nil {
							if orig, ok := queryOrigins[flag.Name]; ok {
								queryFlags[orig] = vals
							}
						}
						return
					}
					val := flag.Value.String()
					if orig, ok := headerOrigins[flag.Name]; ok {
						headerFlags[orig] = val
					} else if orig, ok := queryOrigins[flag.Name]; ok {
						queryFlags[orig] = []string{val}
					} else if orig, ok := cookieOrigins[flag.Name]; ok {
						cookieFlags[orig] = val
					}
				})

				if err := validateParams(cmd, pi, args); err != nil {
					return err
				}

				// --dry-run prints the request that would be sent and exits
				// without sending it. Injected headers and editor-composed
				// bodies are deliberately not part of a dry run: those steps
				// have side effects (running commands, opening an editor).
				if flagEnabled(cmd, dryRunFlag) {
					requestURL := requestPath
					if baseURL, err := httpclient.ResolveBaseURL(doc, opts.BaseURL); err == nil {
						requestURL = httpclient.JoinURL(baseURL, requestPath)
					}
					dumpRequest(pi, requestURL, headerFlags, queryFlags, cookieFlags, args)
					return nil
				}

				if httpclient.SupportsExecution(pi.Method) {
					if err := applyInjected(headerFlags, queryFlags, opts.Inject); err != nil {
						return err
					}
					sensitive := inject.SensitiveHeaders(opts.Inject)
					baseURL, err := httpclient.ResolveBaseURL(doc, opts.BaseURL)
					if err != nil {
						return err
					}
					fullURL := httpclient.JoinURL(baseURL, requestPath)

					var bodyBytes []byte
					contentType := ""
					switch {
					case flagEnabled(cmd, stdinFlag) && pi.Method != http.MethodPost && pi.Method != http.MethodPut && pi.Method != http.MethodPatch:
						return fmt.Errorf("--stdin can only be used with POST, PUT, and PATCH operations")
					case flagEnabled(cmd, stdinFlag):
						// --stdin flow: the request body is read from standard
						// input instead of being composed in $EDITOR.
						bodyBytes, contentType, err = readStdinBody(pi.Operation.Body)
						if err != nil {
							return err
						}
					case pi.Method == http.MethodPut, pi.Method == http.MethodPatch:
						// PUT/PATCH flow: fetch the current representation of the
						// resource with a GET request, open it in $EDITOR, and send
						// the saved body as the request body.
						bodyBytes, contentType, err = fetchEditBody(pi, fullURL, headerFlags, cookieFlags, sensitive)
						if err != nil {
							if errors.Is(err, body.ErrEditorCancelled) {
								fmt.Fprintln(os.Stderr, "request cancelled: editor exited without saving")
								return nil
							}
							return err
						}
					case pi.Method == http.MethodPost && pi.Operation.Body != nil:
						// Open $EDITOR pre-populated with an example request body;
						// the saved content is converted to the media type the
						// spec declares (YAML and JSON types are converted from
						// the editor's YAML; anything else is sent verbatim).
						edited, err := body.EditRequestBody(pi.Operation.Body)
						if err != nil {
							if errors.Is(err, body.ErrEditorCancelled) {
								fmt.Fprintln(os.Stderr, "request cancelled: editor exited without saving")
								return nil
							}
							return err
						}
						bodyBytes, err = body.EncodeRequestBody(edited, pi.Operation.Body.MediaType)
						if err != nil {
							return err
						}
						contentType = pi.Operation.Body.MediaType
					}

					logging.Printf("=== %s %s ===\n", pi.Method, fullURL)
					return httpclient.PerformRequest(httpclient.Request{
						Method:      pi.Method,
						URL:         fullURL,
						Headers:     headerFlags,
						Query:       queryFlags,
						Cookies:     cookieFlags,
						Sensitive:   sensitive,
						Body:        bodyBytes,
						ContentType: contentType,
					})
				}

				dumpRequest(pi, requestPath, headerFlags, queryFlags, cookieFlags, args)

				return nil
			},
		}

		// Register one prefixed flag per parameter of each flag-able location.
		for _, loc := range flagLocations {
			params := pi.Parameters[loc.in]
			names := flagNames[loc.in]
			for i, p := range params {
				name := names[i]
				defaultVal := ""
				if p.Schema != nil && len(p.Schema.Enum) > 0 {
					defaultVal = p.Schema.Enum[0]
				}
				if loc.in == "query" && p.Schema != nil && p.Schema.IsArray {
					// Array-typed query parameters get a repeatable flag:
					// each occurrence adds a value, sent as a repeated
					// query key. The enum default of a scalar flag does not
					// apply (element constraints live in the schema's items,
					// which karl does not extract), so the default is empty.
					cmd.Flags().StringArray(name, nil, flagUsage(p.Desc, p.Required))
					continue
				}
				cmd.Flags().String(name, defaultVal, flagUsage(p.Desc, p.Required))
			}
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

// applyInjected runs each rule's command and merges its output into the
// request: header rules into headerFlags, query rules into queryFlags. An
// explicit flag value wins in both cases: header names are compared
// case-insensitively (as HTTP does), query parameter names case-sensitively
// (as query names are).
func applyInjected(headerFlags map[string]string, queryFlags map[string][]string, rules []config.InjectRule) error {
	var headerRules, queryRules []config.InjectRule
	for _, rule := range rules {
		if strings.EqualFold(rule.Into, "query") {
			queryRules = append(queryRules, rule)
		} else {
			headerRules = append(headerRules, rule)
		}
	}
	if len(headerRules) > 0 {
		values, err := inject.Values(context.Background(), headerRules)
		if err != nil {
			return err
		}
		for name, value := range values {
			if !hasHeaderFold(headerFlags, name) {
				headerFlags[name] = value
			}
		}
	}
	if len(queryRules) > 0 {
		values, err := inject.Values(context.Background(), queryRules)
		if err != nil {
			return err
		}
		for name, value := range values {
			if _, ok := queryFlags[name]; !ok {
				queryFlags[name] = []string{value}
			}
		}
	}
	return nil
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
		logging.Printf("warning: could not fetch current resource (%v)\n", err)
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

// forceFlag names the global flag that skips karl's client-side validation of
// generated commands (required parameters, enum, pattern, numeric bounds).
const forceFlag = "force"

// stdinFlag names the global flag that reads the request body from standard
// input instead of opening $EDITOR (POST, PUT, and PATCH operations).
const stdinFlag = "stdin"

// readStdinBody reads the whole request body from standard input and converts
// it to the wire format the spec declares: YAML and JSON media types are
// interpreted as YAML (JSON is a subset) and converted; any other media type is
// sent verbatim. When the spec declares no media type, the body is sent as
// JSON. Empty stdin is an error: there would be nothing to send.
func readStdinBody(declared *body.RequestBody) ([]byte, string, error) {
	data, err := io.ReadAll(os.Stdin)
	if err != nil {
		return nil, "", fmt.Errorf("failed to read request body from stdin: %w", err)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, "", errors.New("request body from stdin is empty; nothing to send")
	}
	mediaType := ""
	if declared != nil {
		mediaType = declared.MediaType
	}
	if mediaType == "" {
		mediaType = "application/json"
	}
	encoded, err := body.EncodeRequestBody(data, mediaType)
	if err != nil {
		return nil, "", err
	}
	return encoded, mediaType, nil
}

// dryRunFlag names the global flag that prints the request that would be sent
// instead of sending it.
const dryRunFlag = "dry-run"

// flagEnabled reports whether a boolean flag is set on cmd. A flag that does
// not exist on the command (e.g. a generated command run standalone in a test,
// without the root's persistent flags) reports false.
func flagEnabled(cmd *cobra.Command, name string) bool {
	v, err := cmd.Flags().GetBool(name)
	return err == nil && v
}

// flagLocations lists the parameter locations that become prefixed flags, in
// the order they are validated.
var flagLocations = []struct{ in, prefix string }{
	{"header", "h-"},
	{"query", "q-"},
	{"cookie", "c-"},
}

// flagName returns the flag name karl registers for a parameter: the location
// prefix plus the lowercased, sanitized parameter name. A name that sanitizes
// away entirely falls back to "param" so the flag always has a usable name.
func flagName(prefix, name string) string {
	sanitized := strings.ToLower(sanitizeFlagName(name))
	if sanitized == "" {
		sanitized = "param"
	}
	return prefix + sanitized
}

// uniqueFlagNames returns the flag name for each parameter, in order. Names
// that collide within a location get a numeric suffix ("-2", "-3", ...), so
// every parameter keeps its own flag even when the spec declares parameter
// names that sanitize to the same string (e.g. "filter" and "Filter").
func uniqueFlagNames(params []spec.Param, prefix string) []string {
	names := make([]string, len(params))
	seen := make(map[string]bool, len(params))
	for i, p := range params {
		base := flagName(prefix, p.Name)
		name := base
		for n := 2; seen[name]; n++ {
			name = fmt.Sprintf("%s-%d", base, n)
		}
		seen[name] = true
		names[i] = name
	}
	return names
}

// uniqueCommandName returns name, or a numeric-suffixed variant when name has
// already been taken by another operation, so operations whose names collide
// still produce distinct commands. The rename is logged under verbose mode.
func uniqueCommandName(seen map[string]bool, name string) string {
	if !seen[name] {
		seen[name] = true
		return name
	}
	for n := 2; ; n++ {
		candidate := fmt.Sprintf("%s-%d", name, n)
		if !seen[candidate] {
			seen[candidate] = true
			logging.Printf("command name %q is used by more than one operation; renamed one to %q", name, candidate)
			return candidate
		}
	}
}

// flagUsage returns the help text for a parameter's flag, marking required
// parameters so the requirement is visible in help output. pflag's own
// MarkRequired is not used because it fires before RunE and cannot honor
// --force.
func flagUsage(desc string, required bool) string {
	if !required {
		return desc
	}
	if desc == "" {
		return "(required)"
	}
	return desc + " (required)"
}

// validateParams enforces the spec's constraints on the request the user
// composed: required presence and per-value constraints (enum, pattern,
// numeric bounds) for positional path arguments and flags alike. The --force
// flag skips validation entirely so the request is sent exactly as given.
func validateParams(cmd *cobra.Command, pi spec.PathItem, args []string) error {
	if flagEnabled(cmd, forceFlag) {
		return nil
	}
	var missing []string
	var valueErrs []error
	// Path parameters are positional arguments. The command's Args function
	// has already enforced the count, so only value constraints apply here.
	for i, pp := range getOrderedPathParams(pi.Path, pi.Parameters) {
		if i >= len(args) {
			break
		}
		if pp.Schema != nil && !pp.Schema.IsArray {
			if err := validate.Value(pp.Name, pp.Schema, args[i]); err != nil {
				valueErrs = append(valueErrs, err)
			}
		}
	}
	for _, loc := range flagLocations {
		params := pi.Parameters[loc.in]
		names := uniqueFlagNames(params, loc.prefix)
		for i, p := range params {
			name := names[i]
			f := cmd.Flags().Lookup(name)
			if f == nil || !f.Changed {
				if p.Required {
					missing = append(missing, "--"+name)
				}
				continue
			}
			if p.Schema != nil && p.Schema.IsArray {
				// Array-typed parameter: element constraints live in the
				// schema's items, which karl does not extract; only the
				// required check applies.
				continue
			}
			if err := validate.Value("--"+name, p.Schema, f.Value.String()); err != nil {
				valueErrs = append(valueErrs, err)
			}
		}
	}
	// Report every problem at once: missing required parameters first, then
	// value violations. errors.Join skips nil entries, so the combination is
	// nil exactly when there is nothing to report.
	return errors.Join(append([]error{validate.Required(missing)}, valueErrs...)...)
}

// dumpRequest prints the request karl would send: the request line, headers,
// cookies, query parameters, and path parameters. It backs --dry-run and the
// dry run for methods karl cannot execute. The output goes through the
// verbose-gated logging channel.
func dumpRequest(pi spec.PathItem, requestURL string, headerFlags map[string]string, queryFlags map[string][]string, cookieFlags map[string]string, args []string) {
	pathParams := getOrderedPathParams(pi.Path, pi.Parameters)

	logging.Printf("=== %s %s ===\n", pi.Method, requestURL)
	logging.Printf("Operation: %s\n", pi.Operation.OperationID)
	if len(pi.Operation.Tags) > 0 {
		logging.Printf("Tags: %s\n", strings.Join(pi.Operation.Tags, ", "))
	}
	logging.Printf("\n--- Headers ---\n")
	for k, v := range headerFlags {
		logging.Printf("  %s: %s\n", k, v)
	}
	if len(cookieFlags) > 0 {
		logging.Printf("\n--- Cookies ---\n")
		for k, v := range cookieFlags {
			logging.Printf("  %s: %s\n", k, v)
		}
	}
	logging.Printf("\n--- Query Params ---\n")
	for k, values := range queryFlags {
		for _, v := range values {
			logging.Printf("  %s: %s\n", k, v)
		}
	}
	if len(pathParams) > 0 {
		logging.Printf("\n--- Path Parameters ---\n")
		for i, pp := range pathParams {
			if i < len(args) {
				logging.Printf("  %s: %s\n", pp.Name, args[i])
			}
		}
	}
}

// flagOriginMap maps generated flag names (e.g. "h-x-api-key") back to the
// original parameter names declared in the spec (e.g. "X-Api-Key"). names is
// the parallel slice of flag names produced by uniqueFlagNames.
func flagOriginMap(params []spec.Param, names []string) map[string]string {
	m := make(map[string]string, len(params))
	for i, p := range params {
		m[names[i]] = p.Name
	}
	return m
}

// formatPathPlaceholders renders the ordered path parameters as a
// space-separated list of {name} placeholders, e.g. "{owner} {repo}".
func formatPathPlaceholders(pathParams []spec.Param) string {
	parts := make([]string, len(pathParams))
	for i, p := range pathParams {
		parts[i] = "{" + p.Name + "}"
	}
	return strings.Join(parts, " ")
}

// resolveCommandName returns the command name for an operation. When a command
// name template is declared — the API's CommandTemplate, overridden per
// operation by a CommandOverrides entry matching the operationId — the name is
// the rendered template; otherwise the built-in default naming applies
// (commandName). A rendered name must be a single token: an empty or
// whitespace-containing result is an error, because cobra takes the first
// whitespace-delimited word of Use as the command name.
func resolveCommandName(opts Options, pi spec.PathItem) (string, error) {
	tmplText := opts.CommandTemplate
	if t, ok := opts.CommandOverrides[pi.Operation.OperationID]; ok {
		tmplText = t
	}
	if tmplText == "" {
		return commandName(pi), nil
	}

	tmpl, err := nametpl.Parse(tmplText)
	if err != nil {
		return "", fmt.Errorf("invalid command name template for operation %q: %w", operationDesc(pi), err)
	}
	rendered, err := nametpl.Render(tmpl, templateData(opts.APIName, pi))
	if err != nil {
		return "", fmt.Errorf("command name template for operation %q: %w", operationDesc(pi), err)
	}
	switch {
	case strings.ContainsAny(rendered, " \t\r\n"):
		return "", fmt.Errorf("command name template for operation %q rendered %q, which contains whitespace; command names must be a single token", operationDesc(pi), rendered)
	case strings.TrimSpace(rendered) == "":
		return "", fmt.Errorf("command name template for operation %q rendered an empty name", operationDesc(pi))
	}
	return rendered, nil
}

// operationDesc describes an operation for error messages: its operationId when
// declared, otherwise "METHOD /path".
func operationDesc(pi spec.PathItem) string {
	if pi.Operation.OperationID != "" {
		return pi.Operation.OperationID
	}
	return pi.Method + " " + pi.Path
}

// templateData builds the template data for an operation: build-time metadata
// only (see karl/internal/nametpl).
func templateData(apiName string, pi spec.PathItem) nametpl.Data {
	data := nametpl.Data{
		APIName:      apiName,
		OperationID:  pi.Operation.OperationID,
		Method:       strings.ToUpper(pi.Method),
		Path:         pi.Path,
		Tags:         pi.Operation.Tags,
		QueryParams:  paramNames(pi.Parameters["query"]),
		HeaderParams: paramNames(pi.Parameters["header"]),
		CookieParams: paramNames(pi.Parameters["cookie"]),
	}
	if pp, ok := pi.Parameters["path"]; ok {
		data.PathParams = paramNames(spec.PathParamOrder(pi.Path, pp))
	}
	return data
}

// paramNames lists the names of params, in order.
func paramNames(params []spec.Param) []string {
	names := make([]string, len(params))
	for i, p := range params {
		names[i] = p.Name
	}
	return names
}

// commandName determines the command name for an operation.
func commandName(pi spec.PathItem) string {
	// Priority 1: use operationId (converted to kebab-case). Some specs use
	// "/" in operationIds (e.g. "pulls/list"); replace those with "-" so the
	// command name stays a single token.
	if pi.Operation.OperationID != "" {
		return toKebabCase(strings.ReplaceAll(pi.Operation.OperationID, "/", "-"))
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

// toKebabCase converts a camelCase or PascalCase string to kebab-case
// (see nametpl.ToKebabCase).
func toKebabCase(s string) string {
	return nametpl.ToKebabCase(s)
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
