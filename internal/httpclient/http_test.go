package httpclient

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mchlumsky/karl/internal/logging"
	"github.com/mchlumsky/karl/internal/spec"
)

// stubDoc is a minimal spec.SpecDoc implementation for unit-testing base URL resolution.
type stubDoc struct {
	base string
}

func (s stubDoc) Kind() string               { return "stub" }
func (s stubDoc) PathItems() []spec.PathItem { return nil }
func (s stubDoc) BaseURL() string            { return s.base }

func TestSupportsExecution(t *testing.T) {
	tests := []struct {
		method string
		want   bool
	}{
		{"GET", true},
		{"get", true},
		{"HEAD", true},
		{"head", true},
		{"DELETE", true},
		{"delete", true},
		{"POST", true},
		{"post", true},
		{"PUT", true},
		{"put", true},
		{"PATCH", true},
		{"patch", true},
		{"OPTIONS", true},
		{"options", true},
		{"TRACE", true},
		{"trace", true},
	}

	for _, tt := range tests {
		t.Run(tt.method, func(t *testing.T) {
			if got := SupportsExecution(tt.method); got != tt.want {
				t.Errorf("SupportsExecution(%q) = %v, want %v", tt.method, got, tt.want)
			}
		})
	}
}

func TestSetTimeout(t *testing.T) {
	orig := httpClient
	t.Cleanup(func() { httpClient = orig })

	httpClient = &http.Client{}
	SetTimeout(5 * time.Second)
	if httpClient.Timeout != 5*time.Second {
		t.Errorf("client timeout = %v, want 5s", httpClient.Timeout)
	}
}

func TestFetchResource(t *testing.T) {
	var gotHeaders http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("method = %q, want GET", r.Method)
		}
		gotHeaders = r.Header.Clone()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"name":"fido"}`))
	}))
	t.Cleanup(srv.Close)

	body, contentType, err := FetchResource(srv.URL+"/pets/1", map[string]string{"X-Request-ID": "abc"}, map[string]string{"session": "sess-1"}, nil)
	if err != nil {
		t.Fatalf("FetchResource failed: %v", err)
	}
	if string(body) != `{"name":"fido"}` {
		t.Errorf("body = %q, want the response body", body)
	}
	if contentType != "application/json" {
		t.Errorf("content type = %q, want application/json", contentType)
	}
	if gotHeaders.Get("X-Request-ID") != "abc" {
		t.Errorf("X-Request-ID header = %q, want abc", gotHeaders.Get("X-Request-ID"))
	}
	if !strings.Contains(gotHeaders.Get("Cookie"), "session=sess-1") {
		t.Errorf("cookie session=sess-1 missing from %q", gotHeaders.Get("Cookie"))
	}
}

func TestFetchResourceErrorsOnNon2xx(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)

	_, _, err := FetchResource(srv.URL+"/pets/404", nil, nil, nil)
	if err == nil {
		t.Fatal("expected an error for a non-2xx response")
	}
	if !strings.Contains(err.Error(), "404") {
		t.Errorf("error %q should mention the status", err)
	}
}

func TestNormalizeBaseURL(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    string
		wantErr bool
	}{
		{name: "adds scheme when missing", input: "example.com", want: "http://example.com"},
		{name: "keeps explicit scheme", input: "https://example.com", want: "https://example.com"},
		{name: "trims trailing slash", input: "https://example.com/", want: "https://example.com"},
		{name: "trims trailing slash and keeps path", input: "https://example.com/api/v1/", want: "https://example.com/api/v1"},
		{name: "host with port", input: "localhost:8080", want: "http://localhost:8080"},
		{name: "empty input", input: "", wantErr: true},
		{name: "missing host", input: "http://", wantErr: true},
		{name: "invalid URL", input: "http://%zz", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := normalizeBaseURL(tt.input)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("normalizeBaseURL(%q) expected error, got %q", tt.input, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("normalizeBaseURL(%q) unexpected error: %v", tt.input, err)
			}
			if got != tt.want {
				t.Errorf("normalizeBaseURL(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestJoinURL(t *testing.T) {
	tests := []struct {
		name string
		base string
		path string
		want string
	}{
		{name: "base without trailing slash", base: "https://api.example.com", path: "/books", want: "https://api.example.com/books"},
		{name: "base with trailing slash", base: "https://api.example.com/", path: "/books", want: "https://api.example.com/books"},
		{name: "path without leading slash", base: "https://api.example.com", path: "books", want: "https://api.example.com/books"},
		{name: "base with path prefix", base: "https://api.example.com/api/v1", path: "/books", want: "https://api.example.com/api/v1/books"},
		{name: "empty path", base: "https://api.example.com", path: "", want: "https://api.example.com/"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := JoinURL(tt.base, tt.path); got != tt.want {
				t.Errorf("JoinURL(%q, %q) = %q, want %q", tt.base, tt.path, got, tt.want)
			}
		})
	}
}

func TestResolveBaseURL(t *testing.T) {
	t.Run("env var overrides spec", func(t *testing.T) {
		t.Setenv(BaseURLEnvVar, "https://override.example.com")
		got, err := ResolveBaseURL(stubDoc{base: "https://spec.example.com"}, "")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != "https://override.example.com" {
			t.Errorf("ResolveBaseURL = %q, want override", got)
		}
	})

	t.Run("config base URL overrides spec", func(t *testing.T) {
		t.Setenv(BaseURLEnvVar, "")
		got, err := ResolveBaseURL(stubDoc{base: "https://spec.example.com"}, "https://config.example.com")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != "https://config.example.com" {
			t.Errorf("ResolveBaseURL = %q, want the config base URL", got)
		}
	})

	t.Run("env var overrides config base URL", func(t *testing.T) {
		t.Setenv(BaseURLEnvVar, "https://env.example.com")
		got, err := ResolveBaseURL(stubDoc{base: "https://spec.example.com"}, "https://config.example.com")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != "https://env.example.com" {
			t.Errorf("ResolveBaseURL = %q, want the env var base URL", got)
		}
	})

	t.Run("falls back to spec base URL", func(t *testing.T) {
		t.Setenv(BaseURLEnvVar, "")
		got, err := ResolveBaseURL(stubDoc{base: "https://spec.example.com/"}, "")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != "https://spec.example.com" {
			t.Errorf("ResolveBaseURL = %q, want spec base", got)
		}
	})

	t.Run("errors when no source provides a base URL", func(t *testing.T) {
		t.Setenv(BaseURLEnvVar, "")
		_, err := ResolveBaseURL(stubDoc{base: ""}, "")
		if err == nil {
			t.Fatal("expected error when no base URL is available")
		}
		if !strings.Contains(err.Error(), BaseURLEnvVar) {
			t.Errorf("error %q should mention %s", err, BaseURLEnvVar)
		}
	})
}

// TestPerformRequestLogging verifies the verbose gating of the request and
// response diagnostics: with verbose mode off nothing is logged, with it on
// the full request/response including headers is logged.
func TestPerformRequestLogging(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"hello":"world"}`))
	}))
	t.Cleanup(srv.Close)

	var buf bytes.Buffer
	logging.SetOutput(&buf)
	origVerbose := logging.Verbose()
	t.Cleanup(func() {
		logging.SetOutput(os.Stderr)
		logging.SetVerbose(origVerbose)
	})

	t.Run("verbose off writes nothing", func(t *testing.T) {
		logging.SetVerbose(false)
		buf.Reset()
		if err := PerformRequest(Request{Method: http.MethodGet, URL: srv.URL + "/books", Headers: map[string]string{"X-Api-Key": "***"}}); err != nil {
			t.Fatalf("PerformRequest failed: %v", err)
		}
		if buf.Len() != 0 {
			t.Errorf("verbose mode off should suppress the request diagnostics, got:\n%s", buf.String())
		}
	})

	t.Run("verbose on logs the full request and response", func(t *testing.T) {
		logging.SetVerbose(true)
		buf.Reset()
		if err := PerformRequest(Request{Method: http.MethodGet, URL: srv.URL + "/books", Headers: map[string]string{"X-Api-Key": "***"}}); err != nil {
			t.Fatalf("PerformRequest failed: %v", err)
		}
		out := buf.String()
		for _, want := range []string{
			"--> GET",                        // request line
			"/books",                         // request URL
			"X-Api-Key: ***",                 // request header
			"<-- 200 OK",                     // response status line
			"Content-Type: application/json", // response header
			`{"hello":"world"}`,              // response body
		} {
			if !strings.Contains(out, want) {
				t.Errorf("verbose output missing %q:\n%s", want, out)
			}
		}
	})
}

// TestPerformRequestMasksSensitiveHeaders verifies that headers named in the
// sensitive map have their values masked in the verbose diagnostic output
// (in both the request and response directions), while the request that is
// actually sent carries the real values.
func TestPerformRequestMasksSensitiveHeaders(t *testing.T) {
	var gotAPIKey string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAPIKey = r.Header.Get("X-Api-Key")
		w.Header().Set("X-Api-Key", "server-echo")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	var buf bytes.Buffer
	logging.SetOutput(&buf)
	origVerbose := logging.Verbose()
	t.Cleanup(func() {
		logging.SetOutput(os.Stderr)
		logging.SetVerbose(origVerbose)
	})

	logging.SetVerbose(true)
	buf.Reset()
	err := PerformRequest(Request{
		Method:    http.MethodGet,
		URL:       srv.URL + "/books",
		Headers:   map[string]string{"X-Api-Key": "sk-***"},
		Sensitive: map[string]bool{"X-Api-Key": true},
	})
	if err != nil {
		t.Fatalf("PerformRequest failed: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "X-Api-Key: ***") {
		t.Errorf("verbose output should mask the sensitive header:\n%s", out)
	}
	if strings.Contains(out, "sk-***") || strings.Contains(out, "server-echo") {
		t.Errorf("verbose output should not contain the sensitive values:\n%s", out)
	}
	if gotAPIKey != "sk-***" {
		t.Errorf("server received X-Api-Key = %q, want the real value", gotAPIKey)
	}
}

// captureStdout runs fn with os.Stdout redirected to a pipe and returns what
// fn wrote to stdout.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	orig := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	os.Stdout = w
	fn()
	_ = w.Close()
	os.Stdout = orig
	out, err := io.ReadAll(r)
	_ = r.Close()
	if err != nil {
		t.Fatalf("reading captured stdout: %v", err)
	}
	return string(out)
}

func TestPrettyJSON(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "compact JSON is indented",
			input: `{"a":1,"b":[1,2]}`,
			want:  "{\n  \"a\": 1,\n  \"b\": [\n    1,\n    2\n  ]\n}",
		},
		{
			name:  "already-indented JSON is normalized",
			input: "{\n    \"a\": 1\n}",
			want:  "{\n  \"a\": 1\n}",
		},
		{
			name:  "key order and number digits are preserved",
			input: `{"b":1,"a":12345678901234567890}`,
			want:  "{\n  \"b\": 1,\n  \"a\": 12345678901234567890\n}",
		},
		{
			name:  "invalid JSON is written verbatim",
			input: "not json",
			want:  "not json",
		},
		{
			name:  "trailing garbage is written verbatim",
			input: `{"a":1} oops`,
			want:  `{"a":1} oops`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := string(prettyJSON([]byte(tt.input))); got != tt.want {
				t.Errorf("prettyJSON(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestSetOutputFormat(t *testing.T) {
	t.Cleanup(func() { _ = SetOutputFormat(OutputYAML) })

	// The accepted names are matched case-insensitively and ignore surrounding
	// whitespace.
	for _, name := range []string{"json", "JSON", "yaml", "YAML", " yaml "} {
		if err := SetOutputFormat(name); err != nil {
			t.Errorf("SetOutputFormat(%q) returned error: %v", name, err)
		}
	}
	for _, name := range []string{"", "default", "xml", "bogus"} {
		err := SetOutputFormat(name)
		if err == nil {
			t.Errorf("SetOutputFormat(%q) returned nil error", name)
			continue
		}
		if !strings.Contains(err.Error(), "json, yaml") {
			t.Errorf("SetOutputFormat(%q) error %q does not name the supported formats", name, err)
		}
	}
}

func TestPerformRequestOutputFormat(t *testing.T) {
	// Keep the test hermetic regardless of the developer's color environment:
	// captured stdout is a pipe, so no color is ever expected.
	t.Setenv("NO_COLOR", "")
	t.Setenv("CLICOLOR_FORCE", "")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"hello":"world"}`))
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { _ = SetOutputFormat(OutputYAML) })

	t.Run("json format writes the response body pretty-printed to stdout", func(t *testing.T) {
		if err := SetOutputFormat(OutputJSON); err != nil {
			t.Fatalf("SetOutputFormat failed: %v", err)
		}
		out := captureStdout(t, func() {
			if err := PerformRequest(Request{Method: http.MethodGet, URL: srv.URL + "/books"}); err != nil {
				t.Errorf("PerformRequest failed: %v", err)
			}
		})
		// The JSON response body is pretty-printed (two-space indent).
		want := "{\n  \"hello\": \"world\"\n}\n"
		if out != want {
			t.Errorf("json format wrote %q to stdout, want %q", out, want)
		}
	})

	t.Run("json format pretty-prints colorized output on a terminal", func(t *testing.T) {
		if err := SetOutputFormat(OutputJSON); err != nil {
			t.Fatalf("SetOutputFormat failed: %v", err)
		}
		t.Setenv("CLICOLOR_FORCE", "1")
		out := captureStdout(t, func() {
			if err := PerformRequest(Request{Method: http.MethodGet, URL: srv.URL + "/books"}); err != nil {
				t.Errorf("PerformRequest failed: %v", err)
			}
		})
		// CLICOLOR_FORCE forces color even though the captured stdout is a
		// pipe; the body is still pretty-printed.
		want := "{\n  \x1b[36m\"hello\"\x1b[0m: \x1b[32m\"world\"\x1b[0m\n}\n"
		if out != want {
			t.Errorf("json format wrote %q to stdout, want %q", out, want)
		}
	})

	t.Run("yaml format writes the response body as YAML to stdout", func(t *testing.T) {
		if err := SetOutputFormat(OutputYAML); err != nil {
			t.Fatalf("SetOutputFormat failed: %v", err)
		}
		out := captureStdout(t, func() {
			if err := PerformRequest(Request{Method: http.MethodGet, URL: srv.URL + "/books"}); err != nil {
				t.Errorf("PerformRequest failed: %v", err)
			}
		})
		// The JSON response body is converted to YAML.
		if out != "hello: world\n" {
			t.Errorf("yaml format wrote %q to stdout, want the response body as YAML", out)
		}
	})
}

// TestErrorIncludesResponseBody verifies that a non-2xx response's body is
// included in the returned error, so the API's own error message reaches the
// user.
func TestErrorIncludesResponseBody(t *testing.T) {
	const errBody = `{"error":"widget not found"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(errBody))
	}))
	t.Cleanup(srv.Close)

	err := PerformRequest(Request{Method: http.MethodGet, URL: srv.URL + "/widgets/x"})
	if err == nil {
		t.Fatal("expected an error for a non-2xx response")
	}
	if !strings.Contains(err.Error(), errBody) {
		t.Errorf("error %q should include the response body", err)
	}

	_, _, err = FetchResource(srv.URL+"/widgets/x", nil, nil, nil)
	if err == nil {
		t.Fatal("expected an error for a non-2xx response")
	}
	if !strings.Contains(err.Error(), errBody) {
		t.Errorf("FetchResource error %q should include the response body", err)
	}
}

// TestErrorBodyTruncation verifies that an oversized error body is truncated
// in the error message, and that an empty body adds no suffix.
func TestErrorBodyTruncation(t *testing.T) {
	big := strings.Repeat("x", maxErrorBodyBytes+100)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(big))
	}))
	t.Cleanup(srv.Close)

	err := PerformRequest(Request{Method: http.MethodGet, URL: srv.URL + "/boom"})
	if err == nil {
		t.Fatal("expected an error for a non-2xx response")
	}
	msg := err.Error()
	const prefix = "server responded with 500 Internal Server Error: "
	if !strings.HasPrefix(msg, prefix) {
		t.Errorf("error %q should start with the status line", msg)
	}
	if !strings.HasSuffix(msg, "...") {
		t.Errorf("error %q should end with an ellipsis when the body is truncated", msg)
	}
	if want := len(prefix) + maxErrorBodyBytes + len("..."); len(msg) != want {
		t.Errorf("error message is %d bytes, want %d (truncated to %d body bytes)", len(msg), want, maxErrorBodyBytes)
	}

	// A 400 with no body adds no suffix to the error.
	noBody := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
	}))
	t.Cleanup(noBody.Close)
	err = PerformRequest(Request{Method: http.MethodGet, URL: noBody.URL + "/x"})
	if err == nil {
		t.Fatal("expected an error")
	}
	if strings.HasSuffix(err.Error(), ": ") {
		t.Errorf("error %q should not carry an empty body suffix", err)
	}
}

// TestUserAgent verifies that SetUserAgent sets the User-Agent header on every
// request, and that an explicit header flag wins over it.
func TestUserAgent(t *testing.T) {
	orig := userAgent
	t.Cleanup(func() { userAgent = orig })

	var gotUA string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA = r.Header.Get("User-Agent")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	SetUserAgent("karl/test")
	if err := PerformRequest(Request{Method: http.MethodGet, URL: srv.URL + "/x"}); err != nil {
		t.Fatalf("PerformRequest failed: %v", err)
	}
	if gotUA != "karl/test" {
		t.Errorf("User-Agent = %q, want karl/test", gotUA)
	}

	// An explicit header flag wins over the default User-Agent.
	if err := PerformRequest(Request{Method: http.MethodGet, URL: srv.URL + "/x", Headers: map[string]string{"User-Agent": "custom/1.0"}}); err != nil {
		t.Fatalf("PerformRequest failed: %v", err)
	}
	if gotUA != "custom/1.0" {
		t.Errorf("User-Agent = %q, want the explicit flag value", gotUA)
	}

	// FetchResource carries the same User-Agent.
	SetUserAgent("karl/test")
	if _, _, err := FetchResource(srv.URL+"/x", nil, nil, nil); err != nil {
		t.Fatalf("FetchResource failed: %v", err)
	}
	if gotUA != "karl/test" {
		t.Errorf("FetchResource User-Agent = %q, want karl/test", gotUA)
	}

	// With no User-Agent configured, no override is applied (the Go default is
	// sent instead); the karl value must be gone.
	SetUserAgent("")
	if err := PerformRequest(Request{Method: http.MethodGet, URL: srv.URL + "/x"}); err != nil {
		t.Fatalf("PerformRequest failed: %v", err)
	}
	if gotUA == "karl/test" {
		t.Errorf("User-Agent = %q, want the override removed", gotUA)
	}
}

// TestSetInsecureSkipsTLSVerification verifies that --insecure lets requests
// reach a server with an untrusted certificate, and that turning it back off
// restores verification.
func TestSetInsecureSkipsTLSVerification(t *testing.T) {
	origTransport := httpClient.Transport
	t.Cleanup(func() { httpClient.Transport = origTransport })

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	t.Cleanup(srv.Close)

	// Without the insecure transport the self-signed certificate is rejected.
	if err := PerformRequest(Request{Method: http.MethodGet, URL: srv.URL + "/x"}); err == nil {
		t.Fatal("expected a certificate error without SetInsecure(true)")
	}

	SetInsecure(true)
	if err := PerformRequest(Request{Method: http.MethodGet, URL: srv.URL + "/x"}); err != nil {
		t.Fatalf("SetInsecure(true) should skip verification: %v", err)
	}

	SetInsecure(false)
	if err := PerformRequest(Request{Method: http.MethodGet, URL: srv.URL + "/x"}); err == nil {
		t.Fatal("expected a certificate error after SetInsecure(false)")
	}
}

// TestFetchResourceConditional verifies that conditional headers are sent and
// that a 304 response is reported as NotModified with the cached validators.
func TestFetchResourceConditional(t *testing.T) {
	var gotIfNoneMatch string
	var gotIfModifiedSince string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotIfNoneMatch = r.Header.Get("If-None-Match")
		gotIfModifiedSince = r.Header.Get("If-Modified-Since")
		if gotIfNoneMatch == `"v1"` || gotIfModifiedSince == "Mon, 01 Jan 2024 00:00:00 GMT" {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"v1"`)
		w.Header().Set("Last-Modified", "Mon, 01 Jan 2024 00:00:00 GMT")
		w.Header().Set("Content-Type", "application/yaml")
		_, _ = io.WriteString(w, "openapi: 3.0.0")
	}))
	t.Cleanup(srv.Close)

	// First fetch: unconditional; the body and the validators come back.
	res, err := FetchResourceConditional(srv.URL+"/openapi.yaml", nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("first fetch failed: %v", err)
	}
	if res.NotModified {
		t.Error("first fetch should not report NotModified")
	}
	if string(res.Body) != "openapi: 3.0.0" {
		t.Errorf("body = %q, want the response body", res.Body)
	}
	if res.ETag != `"v1"` {
		t.Errorf("ETag = %q, want %q", res.ETag, `"v1"`)
	}
	if res.LastModified != "Mon, 01 Jan 2024 00:00:00 GMT" {
		t.Errorf("Last-Modified = %q", res.LastModified)
	}

	// Second fetch: conditional on the ETag; the server answers 304.
	cond := map[string]string{"If-None-Match": res.ETag}
	res2, err := FetchResourceConditional(srv.URL+"/openapi.yaml", nil, nil, nil, cond)
	if err != nil {
		t.Fatalf("conditional fetch failed: %v", err)
	}
	if !res2.NotModified {
		t.Error("conditional fetch should report NotModified")
	}
	if res2.Body != nil {
		t.Errorf("304 response should have no body, got %q", res2.Body)
	}
	if gotIfNoneMatch != `"v1"` {
		t.Errorf("If-None-Match = %q, want %q", gotIfNoneMatch, `"v1"`)
	}

	// Third fetch: conditional on Last-Modified only; also 304.
	condLM := map[string]string{"If-Modified-Since": "Mon, 01 Jan 2024 00:00:00 GMT"}
	res3, err := FetchResourceConditional(srv.URL+"/openapi.yaml", nil, nil, nil, condLM)
	if err != nil {
		t.Fatalf("Last-Modified conditional fetch failed: %v", err)
	}
	if !res3.NotModified {
		t.Error("Last-Modified conditional fetch should report NotModified")
	}
	if gotIfModifiedSince != "Mon, 01 Jan 2024 00:00:00 GMT" {
		t.Errorf("If-Modified-Since = %q", gotIfModifiedSince)
	}
}
