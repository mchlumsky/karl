package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"karl/internal/cache"
	"karl/internal/config"
	"karl/internal/logging"
)

func TestResolveLogLevel(t *testing.T) {
	tests := []struct {
		name        string
		flagValue   string
		cfgLogLevel string
		envValue    string // value set for KARL_LOG_LEVEL; empty means unset
		want        logging.Level
		wantErr     bool
	}{
		{name: "config value used when flag and env unset", flagValue: "", cfgLogLevel: "debug", want: logging.LevelDebug},
		{name: "empty config value falls back to the default", flagValue: "", cfgLogLevel: "", want: logging.LevelInfo},
		{name: "env overrides config", flagValue: "", cfgLogLevel: "error", envValue: "debug", want: logging.LevelDebug},
		{name: "flag overrides env and config", flagValue: "warn", cfgLogLevel: "error", envValue: "debug", want: logging.LevelWarn},
		{name: "flag only", flagValue: "error", cfgLogLevel: "", want: logging.LevelError},
		{name: "empty flag falls back to env", flagValue: "", cfgLogLevel: "", envValue: "debug", want: logging.LevelDebug},
		{name: "unknown env value is an error", flagValue: "", cfgLogLevel: "", envValue: "verbose", wantErr: true},
		{name: "unknown flag value is an error", flagValue: "verbose", cfgLogLevel: "info", wantErr: true},
		{name: "case-insensitive", flagValue: "DEBUG", cfgLogLevel: "", want: logging.LevelDebug},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(logging.EnvLogLevel, tt.envValue)

			got, err := resolveLogLevel(tt.flagValue, tt.cfgLogLevel)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("resolveLogLevel(%q, %q) expected an error, got level %v", tt.flagValue, tt.cfgLogLevel, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolveLogLevel(%q, %q) unexpected error: %v", tt.flagValue, tt.cfgLogLevel, err)
			}
			if got != tt.want {
				t.Errorf("resolveLogLevel(%q, %q) = %v, want %v", tt.flagValue, tt.cfgLogLevel, got, tt.want)
			}
		})
	}
}

func TestResolveAPIName(t *testing.T) {
	declared := &config.Config{APIs: []config.API{
		{Name: "petstore", Spec: "/specs/petstore.yaml"},
		{Name: "linked", Spec: "/specs/linked.yaml"},
	}}

	tests := []struct {
		name      string
		flagValue string
		envValue  string // value set for KARL_API; empty means unset
		invoked   string // os.Args[0]: the name karl was invoked under
		cfg       *config.Config
		want      string
	}{
		{name: "neither set", invoked: "karl", cfg: declared, want: ""},
		{name: "flag only", flagValue: "petstore", invoked: "karl", cfg: declared, want: "petstore"},
		{name: "env only", envValue: "petstore", invoked: "karl", cfg: declared, want: "petstore"},
		{name: "flag overrides env", flagValue: "flag-api", envValue: "env-api", invoked: "karl", cfg: declared, want: "flag-api"},
		{name: "whitespace-only flag falls back to env", flagValue: "   ", envValue: "env-api", invoked: "karl", cfg: declared, want: "env-api"},
		{name: "whitespace-only env falls back to flag", flagValue: "flag-api", envValue: "   ", invoked: "karl", cfg: declared, want: "flag-api"},
		{name: "value is trimmed", flagValue: " petstore ", invoked: "karl", cfg: declared, want: "petstore"},
		{name: "env value is trimmed", envValue: " petstore ", invoked: "karl", cfg: declared, want: "petstore"},

		// Selection by the invoked command name (symlink/hardlink).
		{name: "invoked name matching a declared API is selected", invoked: "petstore", cfg: declared, want: "petstore"},
		{name: "invoked name with a directory prefix", invoked: "/usr/local/bin/linked", cfg: declared, want: "linked"},
		{name: "invoked name overrides the env", invoked: "linked", envValue: "petstore", cfg: declared, want: "linked"},
		{name: "flag overrides the invoked name", flagValue: "petstore", invoked: "linked", cfg: declared, want: "petstore"},
		{name: "invoked name matching no API falls back to env", invoked: "nope", envValue: "petstore", cfg: declared, want: "petstore"},
		{name: "invoked name matching no API falls back to empty", invoked: "nope", cfg: declared, want: ""},
		{name: "invoked name ignored when no APIs are declared", invoked: "petstore", cfg: config.Default(), want: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(config.EnvAPIName, tt.envValue)

			got := resolveAPIName(tt.flagValue, tt.invoked, tt.cfg)
			if got != tt.want {
				t.Errorf("resolveAPIName(%q, %q) = %q, want %q", tt.flagValue, tt.invoked, got, tt.want)
			}
		})
	}
}

func TestAPINameForInvokedName(t *testing.T) {
	cfg := &config.Config{APIs: []config.API{
		{Name: "petstore", Spec: "/specs/petstore.yaml"},
		{Name: "linked", Spec: "/specs/linked.yaml"},
	}}

	tests := []struct {
		name    string
		invoked string
		cfg     *config.Config
		want    string
	}{
		{name: "exact match", invoked: "petstore", cfg: cfg, want: "petstore"},
		{name: "absolute path prefix is stripped", invoked: "/usr/local/bin/petstore", cfg: cfg, want: "petstore"},
		{name: "relative path prefix is stripped", invoked: "./linked", cfg: cfg, want: "linked"},
		{name: "no match", invoked: "karl", cfg: cfg, want: ""},
		{name: "empty invoked name", invoked: "", cfg: cfg, want: ""},
		{name: "nil config", invoked: "petstore", cfg: nil, want: ""},
		{name: "no APIs declared", invoked: "petstore", cfg: config.Default(), want: ""},
		{name: "a longer name does not match", invoked: "petstores", cfg: cfg, want: ""},
		{name: "matching is case-sensitive", invoked: "Petstore", cfg: cfg, want: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := apiNameForInvokedName(tt.invoked, tt.cfg); got != tt.want {
				t.Errorf("apiNameForInvokedName(%q) = %q, want %q", tt.invoked, got, tt.want)
			}
		})
	}
}

func TestPreparseFlagValue(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
	}{
		{name: "separate value", args: []string{"--api", "petstore"}, want: "petstore"},
		{name: "joined value", args: []string{"--api=petstore"}, want: "petstore"},
		{name: "after a subcommand", args: []string{"get-pet", "--api", "petstore"}, want: "petstore"},
		{name: "last occurrence wins", args: []string{"--api=a", "--api=b"}, want: "b"},
		{name: "missing value", args: []string{"--api"}, want: ""},
		{name: "absent", args: []string{"get-pet", "1"}, want: ""},
		{name: "empty joined value", args: []string{"--api="}, want: ""},
		{name: "terminator hides the flag", args: []string{"--", "--api", "petstore"}, want: ""},
		{name: "unrelated flags are skipped", args: []string{"--log-level", "debug", "--api", "petstore"}, want: "petstore"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := preparseFlagValue(tt.args, "api"); got != tt.want {
				t.Errorf("preparseFlagValue(%v) = %q, want %q", tt.args, got, tt.want)
			}
		})
	}
}

func TestAPINameCompletions(t *testing.T) {
	cfg := &config.Config{APIs: []config.API{
		{Name: "palatine", Spec: "/specs/p.json"},
		{Name: "openapi30", Spec: "/specs/o.yaml"},
	}}

	tests := []struct {
		name       string
		toComplete string
		want       []string
	}{
		{name: "empty prefix lists every API", toComplete: "", want: []string{"palatine", "openapi30"}},
		{name: "prefix filters", toComplete: "o", want: []string{"openapi30"}},
		{name: "no match", toComplete: "zzz", want: nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := apiNameCompletions(cfg, tt.toComplete)
			if len(got) != len(tt.want) {
				t.Fatalf("apiNameCompletions(%q) = %v, want %v", tt.toComplete, got, tt.want)
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Errorf("apiNameCompletions(%q)[%d] = %q, want %q", tt.toComplete, i, got[i], tt.want[i])
				}
			}
		})
	}
}

func TestLogLevelCompletions(t *testing.T) {
	tests := []struct {
		name       string
		toComplete string
		want       []string
	}{
		{name: "empty prefix lists every level", toComplete: "", want: []string{"debug", "info", "warn", "error"}},
		{name: "prefix filters", toComplete: "w", want: []string{"warn"}},
		{name: "no match", toComplete: "zzz", want: nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := logLevelCompletions(tt.toComplete)
			if len(got) != len(tt.want) {
				t.Fatalf("logLevelCompletions(%q) = %v, want %v", tt.toComplete, got, tt.want)
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Errorf("logLevelCompletions(%q)[%d] = %q, want %q", tt.toComplete, i, got[i], tt.want[i])
				}
			}
		})
	}
}

func TestOutputFormatCompletions(t *testing.T) {
	tests := []struct {
		name       string
		toComplete string
		want       []string
	}{
		{name: "empty prefix lists every format", toComplete: "", want: []string{"default", "json", "yaml"}},
		{name: "prefix filters", toComplete: "j", want: []string{"json"}},
		{name: "prefix filters d", toComplete: "d", want: []string{"default"}},
		{name: "prefix filters y", toComplete: "y", want: []string{"yaml"}},
		{name: "no match", toComplete: "zzz", want: nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := outputFormatCompletions(tt.toComplete)
			if len(got) != len(tt.want) {
				t.Fatalf("outputFormatCompletions(%q) = %v, want %v", tt.toComplete, got, tt.want)
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Errorf("outputFormatCompletions(%q)[%d] = %q, want %q", tt.toComplete, i, got[i], tt.want[i])
				}
			}
		})
	}
}

func TestIsShellCompletionRequest(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want bool
	}{
		{name: "__complete", args: []string{"__complete", "--api", "pet"}, want: true},
		{name: "__completeNoDesc", args: []string{"__completeNoDesc", ""}, want: true},
		{name: "normal invocation", args: []string{"--api", "pet"}, want: false},
		{name: "no arguments", args: nil, want: false},
		{name: "completion command is not a completion request", args: []string{"completion", "bash"}, want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isShellCompletionRequest(tt.args); got != tt.want {
				t.Errorf("isShellCompletionRequest(%v) = %v, want %v", tt.args, got, tt.want)
			}
		})
	}
}

func TestResolveSpecPath(t *testing.T) {
	t.Run("no selection uses the first declared API", func(t *testing.T) {
		cfg := &config.Config{APIs: []config.API{
			{Name: "first", Spec: "/specs/first.yaml", BaseURL: "https://first.example.com"},
			{Name: "second", Spec: "/specs/second.yaml"},
		}}

		got, api, err := resolveSpecPath(cfg, "")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != "/specs/first.yaml" {
			t.Errorf("resolveSpecPath = %q, want %q", got, "/specs/first.yaml")
		}
		if api == nil {
			t.Fatal("resolveSpecPath returned no API, want the first declared API")
		}
		if api.BaseURL != "https://first.example.com" {
			t.Errorf("API BaseURL = %q, want %q", api.BaseURL, "https://first.example.com")
		}
	})

	t.Run("selection uses the named API", func(t *testing.T) {
		cfg := &config.Config{APIs: []config.API{
			{Name: "first", Spec: "/specs/first.yaml"},
			{Name: "second", Spec: "/specs/second.yaml", BaseURL: "https://second.example.com"},
		}}

		got, api, err := resolveSpecPath(cfg, "second")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != "/specs/second.yaml" {
			t.Errorf("resolveSpecPath = %q, want %q", got, "/specs/second.yaml")
		}
		if api == nil {
			t.Fatal("resolveSpecPath returned no API, want the named API")
		}
		if api.BaseURL != "https://second.example.com" {
			t.Errorf("API BaseURL = %q, want %q", api.BaseURL, "https://second.example.com")
		}
	})

	t.Run("unknown selection is an error", func(t *testing.T) {
		cfg := &config.Config{APIs: []config.API{{Name: "petstore", Spec: "/specs/petstore.yaml"}}}

		_, _, err := resolveSpecPath(cfg, "nope")
		if err == nil {
			t.Fatal("expected an error for an unknown API name")
		}
		if !strings.Contains(err.Error(), "petstore") {
			t.Errorf("error %q should mention the available API names", err)
		}
	})

	t.Run("no declared APIs falls back to the spec in the current directory", func(t *testing.T) {
		dir := t.TempDir()
		t.Chdir(dir)
		if err := os.WriteFile(filepath.Join(dir, "openapi.yaml"), []byte("openapi: 3.0.0\n"), 0o644); err != nil {
			t.Fatalf("writing spec: %v", err)
		}

		got, api, err := resolveSpecPath(config.Default(), "")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != filepath.Join(".", "openapi.yaml") {
			t.Errorf("resolveSpecPath = %q, want the cwd spec file", got)
		}
		if api != nil {
			t.Errorf("resolveSpecPath returned API %+v, want nil when no API is declared", api)
		}
	})

	t.Run("no declared APIs and no spec file is an error", func(t *testing.T) {
		t.Chdir(t.TempDir())

		if _, _, err := resolveSpecPath(config.Default(), ""); err == nil {
			t.Fatal("expected an error when no spec is available")
		}
	})
}

// remoteSpecYAML is a minimal OpenAPI 3.0 specification served by the test
// server in TestLoadSpecDocRemoteSpec.
const remoteSpecYAML = "openapi: \"3.0.3\"\n" +
	"info:\n  title: Remote API\n  version: \"1.0.0\"\n" +
	"paths:\n  /pets:\n    get:\n      operationId: listPets\n" +
	"      responses:\n        \"200\":\n          description: Successful response\n"

// TestLoadSpecDocRemoteSpec verifies that a spec declared as an http/https URL
// is fetched over HTTP, with the API's inject rules applied as request
// headers, cached under the XDG cache directory, and parsed into a
// command-generating document.
func TestLoadSpecDocRemoteSpec(t *testing.T) {
	// Keep the fetch diagnostics out of the test output.
	logging.SetOutput(io.Discard)
	t.Cleanup(func() { logging.SetOutput(os.Stderr) })

	t.Run("fetches the spec with the injected headers", func(t *testing.T) {
		t.Setenv(cache.EnvXDGCacheHome, t.TempDir())
		var gotAuth string
		var requests int
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests++
			gotAuth = r.Header.Get("Authorization")
			w.Header().Set("Content-Type", "application/yaml")
			_, _ = io.WriteString(w, remoteSpecYAML)
		}))
		t.Cleanup(srv.Close)

		api := &config.API{
			Name: "remote",
			Spec: srv.URL + "/openapi.yaml",
			Inject: []config.InjectRule{{
				Command: []string{"sh", "-c", "echo 'Bearer secret-token'"},
				Name:    "Authorization",
			}},
		}

		doc, err := loadSpecDoc(context.Background(), api.Spec, api)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if requests != 1 {
			t.Errorf("server received %d requests, want 1", requests)
		}
		if gotAuth != "Bearer secret-token" {
			t.Errorf("server received Authorization %q, want %q", gotAuth, "Bearer secret-token")
		}
		if len(doc.PathItems()) == 0 {
			t.Error("fetched spec yielded no path items")
		}
	})

	t.Run("fetch works without inject rules", func(t *testing.T) {
		t.Setenv(cache.EnvXDGCacheHome, t.TempDir())
		var gotAuth string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotAuth = r.Header.Get("Authorization")
			_, _ = io.WriteString(w, remoteSpecYAML)
		}))
		t.Cleanup(srv.Close)

		api := &config.API{Name: "remote", Spec: srv.URL + "/openapi.yaml"}
		doc, err := loadSpecDoc(context.Background(), api.Spec, api)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if gotAuth != "" {
			t.Errorf("server received Authorization %q, want none", gotAuth)
		}
		if len(doc.PathItems()) == 0 {
			t.Error("fetched spec yielded no path items")
		}
	})

	t.Run("non-2xx response is an error", func(t *testing.T) {
		t.Setenv(cache.EnvXDGCacheHome, t.TempDir())
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "not found", http.StatusNotFound)
		}))
		t.Cleanup(srv.Close)

		api := &config.API{Name: "remote", Spec: srv.URL + "/openapi.yaml"}
		if _, err := loadSpecDoc(context.Background(), api.Spec, api); err == nil {
			t.Fatal("expected an error for a non-2xx response")
		}
	})

	t.Run("failing inject command is an error", func(t *testing.T) {
		t.Setenv(cache.EnvXDGCacheHome, t.TempDir())
		var requests int
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests++
			_, _ = io.WriteString(w, remoteSpecYAML)
		}))
		t.Cleanup(srv.Close)

		api := &config.API{
			Name: "remote",
			Spec: srv.URL + "/openapi.yaml",
			Inject: []config.InjectRule{{
				Command: []string{"sh", "-c", "echo oops >&2; exit 3"},
				Name:    "Authorization",
			}},
		}
		if _, err := loadSpecDoc(context.Background(), api.Spec, api); err == nil {
			t.Fatal("expected an error when the inject command fails")
		}
		if requests != 0 {
			t.Errorf("server received %d requests, want 0", requests)
		}
	})

	t.Run("local path sources are read from disk", func(t *testing.T) {
		dir := t.TempDir()
		specPath := filepath.Join(dir, "openapi.yaml")
		if err := os.WriteFile(specPath, []byte(remoteSpecYAML), 0o644); err != nil {
			t.Fatalf("writing spec: %v", err)
		}

		api := &config.API{Name: "local", Spec: specPath}
		doc, err := loadSpecDoc(context.Background(), api.Spec, api)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(doc.PathItems()) == 0 {
			t.Error("spec yielded no path items")
		}
	})

	t.Run("a fresh cached spec avoids a second fetch", func(t *testing.T) {
		t.Setenv(cache.EnvXDGCacheHome, t.TempDir())
		var requests int
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests++
			_, _ = io.WriteString(w, remoteSpecYAML)
		}))
		t.Cleanup(srv.Close)

		// The inject command runs only for the fetch, not for the cache hit.
		injects := filepath.Join(t.TempDir(), "injects")
		api := &config.API{
			Name:     "remote",
			Spec:     srv.URL + "/openapi.yaml",
			CacheTTL: time.Hour,
			Inject: []config.InjectRule{{
				Command: []string{"sh", "-c", fmt.Sprintf("echo inject >> %q; echo 'Bearer t'", injects)},
				Name:    "Authorization",
			}},
		}

		for i := 0; i < 2; i++ {
			doc, err := loadSpecDoc(context.Background(), api.Spec, api)
			if err != nil {
				t.Fatalf("call %d: unexpected error: %v", i+1, err)
			}
			if len(doc.PathItems()) == 0 {
				t.Fatalf("call %d: spec yielded no path items", i+1)
			}
		}
		if requests != 1 {
			t.Errorf("server received %d requests, want 1", requests)
		}
		data, err := os.ReadFile(injects)
		if err != nil {
			t.Fatalf("reading the inject counter: %v", err)
		}
		if got := len(strings.Split(strings.TrimSpace(string(data)), "\n")); got != 1 {
			t.Errorf("inject command ran %d times, want 1", got)
		}
	})

	t.Run("a stale cached spec is fetched again", func(t *testing.T) {
		t.Setenv(cache.EnvXDGCacheHome, t.TempDir())
		var requests int
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests++
			_, _ = io.WriteString(w, remoteSpecYAML)
		}))
		t.Cleanup(srv.Close)

		api := &config.API{Name: "remote", Spec: srv.URL + "/openapi.yaml", CacheTTL: time.Hour}
		if _, err := loadSpecDoc(context.Background(), api.Spec, api); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if requests != 1 {
			t.Fatalf("server received %d requests, want 1", requests)
		}

		// Age the cached entry past the TTL.
		p, err := cache.Path(api.Spec)
		if err != nil {
			t.Fatalf("resolving the cache path: %v", err)
		}
		past := time.Now().Add(-2 * time.Hour)
		if err := os.Chtimes(p, past, past); err != nil {
			t.Fatalf("aging the cache entry: %v", err)
		}

		if _, err := loadSpecDoc(context.Background(), api.Spec, api); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if requests != 2 {
			t.Errorf("server received %d requests, want 2", requests)
		}
	})
}
