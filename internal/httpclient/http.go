package httpclient

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mchlumsky/karl/internal/body"
	"github.com/mchlumsky/karl/internal/config"
	"github.com/mchlumsky/karl/internal/highlight"
	"github.com/mchlumsky/karl/internal/logging"
	"github.com/mchlumsky/karl/internal/spec"
)

// BaseURLEnvVar overrides the base URL derived from the spec.
const BaseURLEnvVar = "KARL_BASE_URL"

// httpClient performs all API requests. It is a var so tests can replace it.
var httpClient = &http.Client{Timeout: config.DefaultHTTPTimeout}

// userAgent is the User-Agent header value sent with every request karl makes.
// main sets it to "karl/<version>" at startup; when empty, no override is
// applied and the Go default is sent instead.
var userAgent string

// SetUserAgent sets the User-Agent header value sent with every request karl
// makes. An explicit request header (e.g. a --h-user-agent flag) still wins.
func SetUserAgent(ua string) {
	userAgent = ua
}

// applyUserAgent sets the default User-Agent on req when one is configured and
// the request does not already carry one.
func applyUserAgent(req *http.Request) {
	if userAgent != "" && req.Header.Get("User-Agent") == "" {
		req.Header.Set("User-Agent", userAgent)
	}
}

// SetTimeout sets the timeout applied to HTTP client operations. It is called
// from main with the httpTimeout from the configuration file (see
// karl/internal/config).
func SetTimeout(d time.Duration) {
	httpClient.Timeout = d
}

// SetInsecure configures the HTTP client to skip TLS certificate verification
// when insecure is true (the --insecure flag). It clones the default
// transport, so proxy settings from the environment (HTTP_PROXY,
// HTTPS_PROXY, NO_PROXY) keep working.
func SetInsecure(insecure bool) {
	tr, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return
	}
	cloned := tr.Clone()
	cloned.TLSClientConfig = &tls.Config{InsecureSkipVerify: insecure}
	httpClient.Transport = cloned
}

// SupportsExecution reports whether karl issues a real HTTP request for the
// given method. The standard OpenAPI/Swagger methods GET, HEAD, DELETE,
// OPTIONS, and TRACE are executed without a body; POST is executed with a body
// composed in $EDITOR (see body.EditRequestBody); PUT and PATCH first fetch the
// current representation of the resource with a GET request, open it in $EDITOR,
// and send the edited body (see body.EditRawBody).
func SupportsExecution(method string) bool {
	switch strings.ToUpper(method) {
	case http.MethodGet, http.MethodHead, http.MethodDelete, http.MethodOptions, http.MethodTrace, http.MethodPost, http.MethodPut, http.MethodPatch:
		return true
	default:
		return false
	}
}

// ResolveBaseURL determines the base URL for API requests. The precedence is:
// the KARL_BASE_URL environment variable, then the baseURL declared for the
// API in the configuration file (cfgBaseURL; "" when the API declares none),
// then the base URL derived from the spec (servers for OpenAPI 3.x,
// host/basePath/schemes for Swagger 2.0).
func ResolveBaseURL(doc spec.SpecDoc, cfgBaseURL string) (string, error) {
	if v := strings.TrimSpace(os.Getenv(BaseURLEnvVar)); v != "" {
		return normalizeBaseURL(v)
	}
	if v := strings.TrimSpace(cfgBaseURL); v != "" {
		return normalizeBaseURL(v)
	}
	if v := strings.TrimSpace(doc.BaseURL()); v != "" {
		return normalizeBaseURL(v)
	}
	return "", fmt.Errorf("no base URL available: set %s, declare a baseURL for the API in the configuration, or declare a server in the spec", BaseURLEnvVar)
}

// normalizeBaseURL ensures the URL has a scheme and no trailing slash.
func normalizeBaseURL(raw string) (string, error) {
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("invalid base URL %q: %w", raw, err)
	}
	if u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("invalid base URL %q: missing scheme or host", raw)
	}
	return strings.TrimSuffix(raw, "/"), nil
}

// JoinURL combines a base URL with an API path, ensuring exactly one slash
// between them.
func JoinURL(base, path string) string {
	return strings.TrimSuffix(base, "/") + "/" + strings.TrimPrefix(path, "/")
}

// maskedValue replaces the value of a sensitive header in karl's diagnostic
// output. See the sensitive flag on inject rules (karl/internal/config).
const maskedValue = "***"

// Output format names accepted by the --output-format flag. OutputJSON writes
// the response body to stdout pretty-printed (indented) so it can be piped
// into other tools. OutputYAML writes the response body to stdout converted to
// YAML; it is the default format.
const (
	OutputJSON = "json"
	OutputYAML = "yaml"
)

// outputFormats lists the supported --output-format values in canonical order.
var outputFormats = []string{OutputJSON, OutputYAML}

// outputFormat is the format selected by the --output-format flag; see
// SetOutputFormat.
var outputFormat = OutputYAML

// SetOutputFormat sets the format used for the response body karl writes to
// stdout. The name is matched case-insensitively and surrounding whitespace is
// ignored. An error naming the supported formats is returned for anything else.
func SetOutputFormat(format string) error {
	switch name := strings.ToLower(strings.TrimSpace(format)); name {
	case OutputJSON:
		outputFormat = OutputJSON
	case OutputYAML:
		outputFormat = OutputYAML
	default:
		return fmt.Errorf("unknown output format %q (supported: %s)", format, strings.Join(outputFormats, ", "))
	}
	return nil
}

// OutputFormats returns the supported --output-format format names.
func OutputFormats() []string {
	return append([]string(nil), outputFormats...)
}

// writeResponseBody writes the response body to stdout when an output format
// that writes to stdout is selected: json writes the body pretty-printed; yaml
// converts the body to YAML first. When stdout is a terminal and color output
// has not been suppressed (see karl/internal/highlight), the body is colorized
// as JSON or YAML accordingly.
func writeResponseBody(respBody []byte) {
	if len(respBody) == 0 {
		return
	}
	colorize := highlight.Enabled()
	switch outputFormat {
	case OutputJSON:
		out := prettyJSON(respBody)
		if colorize {
			out = highlight.JSON(out)
		}
		_, _ = fmt.Fprintln(os.Stdout, string(out))
	case OutputYAML:
		out, err := body.ToYAML(respBody)
		if err != nil {
			// The body is not parseable as YAML; write it verbatim so no
			// response data is lost.
			logging.Printf("warning: could not convert the response body to YAML (%v); writing it verbatim\n", err)
			_, _ = fmt.Fprintln(os.Stdout, string(respBody))
			return
		}
		if colorize {
			out = highlight.YAML(out)
		}
		_, _ = os.Stdout.Write(out)
	}
}

// prettyJSON returns data as JSON indented with two spaces per level, so the
// output is readable in a terminal. Data that is not valid JSON is returned
// unchanged so no response data is lost. The original key order and number
// representations are preserved: json.Indent only adds whitespace.
func prettyJSON(data []byte) []byte {
	var buf bytes.Buffer
	if err := json.Indent(&buf, data, "", "  "); err != nil {
		return data
	}
	return buf.Bytes()
}

// Request describes a single HTTP request for PerformRequest to execute.
type Request struct {
	// Method is the HTTP method (e.g. http.MethodGet).
	Method string
	// URL is the fully resolved request URL, including path parameters.
	URL string
	// Headers are request headers to set (e.g. the --h-* flags).
	Headers map[string]string
	// Query are query parameters; a name mapped to more than one value is
	// sent as repeated URL keys (the OpenAPI default for array-typed query
	// parameters).
	Query map[string][]string
	// Cookies are request cookies to set (e.g. the --c-* flags).
	Cookies map[string]string
	// Sensitive names the headers whose values must be masked in the
	// diagnostic output.
	Sensitive map[string]bool
	// Body is the request body, sent as-is when non-empty.
	Body []byte
	// ContentType is the body's media type; when non-empty it is sent as the
	// Content-Type header, which an explicit Headers entry overrides.
	ContentType string
}

// PerformRequest executes an HTTP request and prints the response. When the
// output format is json or yaml (see SetOutputFormat), the response body is
// also written to stdout (yaml converts the body to YAML first). It returns an
// error for transport failures and for non-2xx/3xx responses so the CLI exits
// non-zero on failure.
func PerformRequest(req Request) error {
	var bodyReader io.Reader
	if len(req.Body) > 0 {
		bodyReader = bytes.NewReader(req.Body)
	}

	httpReq, err := http.NewRequest(req.Method, req.URL, bodyReader)
	if err != nil {
		return fmt.Errorf("invalid request URL %q: %w", req.URL, err)
	}
	applyUserAgent(httpReq)

	// Set the body's Content-Type before applying header flags so that an
	// explicit --h-content-type flag (if the spec declares one) takes
	// precedence.
	if req.ContentType != "" {
		httpReq.Header.Set("Content-Type", req.ContentType)
	}

	for name, value := range req.Headers {
		httpReq.Header.Set(name, value)
	}

	if len(req.Query) > 0 {
		q := httpReq.URL.Query()
		for name, values := range req.Query {
			for _, value := range values {
				q.Add(name, value)
			}
		}
		httpReq.URL.RawQuery = q.Encode()
	}

	if len(req.Cookies) > 0 {
		for name, value := range req.Cookies {
			httpReq.AddCookie(&http.Cookie{Name: name, Value: value})
		}
	}

	logRequest(httpReq, req.Body, req.Sensitive)

	resp, err := httpClient.Do(httpReq)
	if err != nil {
		return fmt.Errorf("request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("failed to read response body: %w", err)
	}

	logResponse(resp, respBody, req.Sensitive)
	writeResponseBody(respBody)

	if resp.StatusCode >= http.StatusBadRequest {
		return fmt.Errorf("server responded with %s%s", resp.Status, errorBodySuffix(respBody))
	}
	return nil
}

// FetchResource performs a GET request to retrieve the current representation
// of a resource. The headers and cookies maps carry the request's header flags
// and cookie flags so that authentication and tracking headers are honored; the
// sensitive map names the headers whose values must be masked in the diagnostic
// output. It returns the response body and its Content-Type, and an error for
// transport failures and non-2xx/3xx responses.
// FetchResult holds the outcome of a FetchResourceConditional call.
type FetchResult struct {
	// Body is the response body. It is nil when the server answered
	// 304 Not Modified.
	Body []byte
	// ContentType is the response's Content-Type header ("" for 304).
	ContentType string
	// NotModified reports whether the server answered 304 Not Modified.
	NotModified bool
	// ETag and LastModified are the response's validator headers, for
	// storing next to a cached body so later fetches can be conditional.
	ETag         string
	LastModified string
}

// FetchResource fetches requestURL with the given headers and cookies and
// returns the response body and its Content-Type. It returns an error for
// transport failures and for responses with a status of 400 or higher.
func FetchResource(requestURL string, headers, cookies map[string]string, sensitive map[string]bool) ([]byte, string, error) {
	res, err := fetchResource(requestURL, headers, cookies, sensitive, nil)
	if err != nil {
		return nil, "", err
	}
	return res.Body, res.ContentType, nil
}

// FetchResourceConditional fetches requestURL with a conditional GET: the
// headers in cond are sent as-is (e.g. If-None-Match, If-Modified-Since),
// letting the server answer 304 Not Modified when the cached copy is still
// current. The result always carries the response's validator headers so they
// can be stored next to the cached body.
func FetchResourceConditional(requestURL string, headers, cookies map[string]string, sensitive map[string]bool, cond map[string]string) (FetchResult, error) {
	return fetchResource(requestURL, headers, cookies, sensitive, cond)
}

// fetchResource performs the GET request shared by FetchResource and
// FetchResourceConditional.
func fetchResource(requestURL string, headers, cookies map[string]string, sensitive map[string]bool, cond map[string]string) (FetchResult, error) {
	req, err := http.NewRequest(http.MethodGet, requestURL, nil)
	if err != nil {
		return FetchResult{}, fmt.Errorf("invalid request URL %q: %w", requestURL, err)
	}
	applyUserAgent(req)

	for name, value := range headers {
		req.Header.Set(name, value)
	}
	for name, value := range cond {
		req.Header.Set(name, value)
	}
	for name, value := range cookies {
		req.AddCookie(&http.Cookie{Name: name, Value: value})
	}

	logRequest(req, nil, sensitive)

	resp, err := httpClient.Do(req)
	if err != nil {
		return FetchResult{}, fmt.Errorf("request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return FetchResult{}, fmt.Errorf("failed to read response body: %w", err)
	}
	logResponse(resp, body, sensitive)
	if resp.StatusCode == http.StatusNotModified {
		return FetchResult{
			NotModified:  true,
			ETag:         resp.Header.Get("ETag"),
			LastModified: resp.Header.Get("Last-Modified"),
		}, nil
	}
	if resp.StatusCode >= http.StatusBadRequest {
		return FetchResult{}, fmt.Errorf("server responded with %s%s", resp.Status, errorBodySuffix(body))
	}
	return FetchResult{
		Body:         body,
		ContentType:  resp.Header.Get("Content-Type"),
		ETag:         resp.Header.Get("ETag"),
		LastModified: resp.Header.Get("Last-Modified"),
	}, nil
}

// maxErrorBodyBytes caps how much of a failed response's body is included in
// the returned error, so a large error page cannot flood the terminal.
const maxErrorBodyBytes = 512

// errorBodySuffix formats a failed response's body for inclusion in an error
// message: "" for an empty body, ": " + the body otherwise. Bodies longer than
// maxErrorBodyBytes are truncated (back to a rune boundary) with an ellipsis.
func errorBodySuffix(body []byte) string {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return ""
	}
	if len(trimmed) > maxErrorBodyBytes {
		cut := maxErrorBodyBytes
		for cut > 0 && !utf8.RuneStart(trimmed[cut]) {
			cut--
		}
		return ": " + string(trimmed[:cut]) + "..."
	}
	return ": " + string(trimmed)
}

// logRequest writes the outgoing request to the log when verbose mode is
// enabled: the request line, all headers, cookies, and the body. Headers named
// in the sensitive map have their values masked.
func logRequest(req *http.Request, body []byte, sensitive map[string]bool) {
	if !logging.Verbose() {
		return
	}
	logging.Printf("--> %s %s\n", req.Method, req.URL)
	logHeaders("-->", req.Header, sensitive)
	for _, c := range req.Cookies() {
		logging.Printf("--> Cookie: %s=%s\n", c.Name, c.Value)
	}
	if len(body) > 0 {
		logging.Printf("--> Body: %s\n", body)
	}
}

// logResponse writes the response diagnostics to the log when verbose mode is
// enabled: the status line, all headers, and the body contents. Headers named
// in the sensitive map have their values masked.
func logResponse(resp *http.Response, body []byte, sensitive map[string]bool) {
	if !logging.Verbose() {
		return
	}
	logging.Printf("<-- %s\n", resp.Status)
	logHeaders("<--", resp.Header, sensitive)
	if len(body) > 0 {
		logging.Printf("<-- Body: %s\n", body)
	}
}

// logHeaders logs every header value under the given arrow prefix, sorted by
// header name so the output is deterministic. Headers named in the sensitive
// map have their values masked.
func logHeaders(arrow string, header http.Header, sensitive map[string]bool) {
	names := make([]string, 0, len(header))
	for name := range header {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		for _, value := range header[name] {
			if sensitive[name] {
				value = maskedValue
			}
			logging.Printf("%s %s: %s\n", arrow, name, value)
		}
	}
}
