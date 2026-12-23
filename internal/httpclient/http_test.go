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

	"karl/internal/logging"
	"karl/internal/spec"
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

// TestPerformRequestLogging verifies the log-level gating of the request and
// response diagnostics: debug logs the full request/response including
// headers, info logs the status line and the response body contents, and warn
// logs nothing for a successful request.
func TestPerformRequestLogging(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"hello":"world"}`))
	}))
	t.Cleanup(srv.Close)

	var buf bytes.Buffer
	logging.SetOutput(&buf)
	origLevel := logging.GetLevel()
	t.Cleanup(func() {
		logging.SetOutput(os.Stderr)
		logging.SetLevel(origLevel)
	})

	t.Run("debug logs the full request and response", func(t *testing.T) {
		logging.SetLevel(logging.LevelDebug)
		buf.Reset()
		if err := PerformRequest(http.MethodGet, srv.URL+"/books", map[string]string{"X-Api-Key": "***"}, nil, nil, nil, nil, ""); err != nil {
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
				t.Errorf("debug output missing %q:\n%s", want, out)
			}
		}
	})

	t.Run("info logs the status line and the response body contents", func(t *testing.T) {
		logging.SetLevel(logging.LevelInfo)
		buf.Reset()
		if err := PerformRequest(http.MethodGet, srv.URL+"/books", map[string]string{"X-Api-Key": "***"}, nil, nil, nil, nil, ""); err != nil {
			t.Fatalf("PerformRequest failed: %v", err)
		}
		out := buf.String()
		if !strings.Contains(out, "Status: 200 OK") {
			t.Errorf("info output missing the status line:\n%s", out)
		}
		if !strings.Contains(out, `Body: {"hello":"world"}`) {
			t.Errorf("info output missing the response body contents:\n%s", out)
		}
		if strings.Contains(out, "X-Api-Key") || strings.Contains(out, "Content-Type") {
			t.Errorf("info output should not include headers:\n%s", out)
		}
	})

	t.Run("warn logs nothing for a successful request", func(t *testing.T) {
		logging.SetLevel(logging.LevelWarn)
		buf.Reset()
		if err := PerformRequest(http.MethodGet, srv.URL+"/books", nil, nil, nil, nil, nil, ""); err != nil {
			t.Fatalf("PerformRequest failed: %v", err)
		}
		if buf.Len() != 0 {
			t.Errorf("warn level should suppress the request diagnostics, got:\n%s", buf.String())
		}
	})
}

// TestPerformRequestMasksSensitiveHeaders verifies that headers named in the
// sensitive map have their values masked in the debug-level diagnostic output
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
	origLevel := logging.GetLevel()
	t.Cleanup(func() {
		logging.SetOutput(os.Stderr)
		logging.SetLevel(origLevel)
	})

	logging.SetLevel(logging.LevelDebug)
	buf.Reset()
	err := PerformRequest(http.MethodGet, srv.URL+"/books",
		map[string]string{"X-Api-Key": "sk-***"}, nil, nil,
		map[string]bool{"X-Api-Key": true}, nil, "")
	if err != nil {
		t.Fatalf("PerformRequest failed: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "X-Api-Key: ***") {
		t.Errorf("debug output should mask the sensitive header:\n%s", out)
	}
	if strings.Contains(out, "sk-***") || strings.Contains(out, "server-echo") {
		t.Errorf("debug output should not contain the sensitive values:\n%s", out)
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

func TestSetOutputFormat(t *testing.T) {
	t.Cleanup(func() { _ = SetOutputFormat(OutputDefault) })

	// An empty name counts as unset and selects the default format; the other
	// accepted names are matched case-insensitively and ignore surrounding
	// whitespace.
	for _, name := range []string{"", "default", "json", "JSON", " Default ", "yaml", "YAML", " yaml "} {
		if err := SetOutputFormat(name); err != nil {
			t.Errorf("SetOutputFormat(%q) returned error: %v", name, err)
		}
	}
	for _, name := range []string{"xml", "bogus"} {
		err := SetOutputFormat(name)
		if err == nil {
			t.Errorf("SetOutputFormat(%q) returned nil error", name)
			continue
		}
		if !strings.Contains(err.Error(), "default, json, yaml") {
			t.Errorf("SetOutputFormat(%q) error %q does not name the supported formats", name, err)
		}
	}
}

func TestPerformRequestOutputFormat(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"hello":"world"}`))
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { _ = SetOutputFormat(OutputDefault) })

	t.Run("default format writes nothing to stdout", func(t *testing.T) {
		if err := SetOutputFormat(OutputDefault); err != nil {
			t.Fatalf("SetOutputFormat failed: %v", err)
		}
		out := captureStdout(t, func() {
			if err := PerformRequest(http.MethodGet, srv.URL+"/books", nil, nil, nil, nil, nil, ""); err != nil {
				t.Errorf("PerformRequest failed: %v", err)
			}
		})
		if out != "" {
			t.Errorf("default format wrote %q to stdout, want nothing", out)
		}
	})

	t.Run("json format writes the response body to stdout", func(t *testing.T) {
		if err := SetOutputFormat(OutputJSON); err != nil {
			t.Fatalf("SetOutputFormat failed: %v", err)
		}
		out := captureStdout(t, func() {
			if err := PerformRequest(http.MethodGet, srv.URL+"/books", nil, nil, nil, nil, nil, ""); err != nil {
				t.Errorf("PerformRequest failed: %v", err)
			}
		})
		if out != "{\"hello\":\"world\"}\n" {
			t.Errorf("json format wrote %q to stdout, want the response body", out)
		}
	})

	t.Run("yaml format writes the response body as YAML to stdout", func(t *testing.T) {
		if err := SetOutputFormat(OutputYAML); err != nil {
			t.Fatalf("SetOutputFormat failed: %v", err)
		}
		out := captureStdout(t, func() {
			if err := PerformRequest(http.MethodGet, srv.URL+"/books", nil, nil, nil, nil, nil, ""); err != nil {
				t.Errorf("PerformRequest failed: %v", err)
			}
		})
		// The JSON response body is converted to YAML.
		if out != "hello: world\n" {
			t.Errorf("yaml format wrote %q to stdout, want the response body as YAML", out)
		}
	})
}
