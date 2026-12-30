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

	"github.com/mchlumsky/karl/internal/cache"
	"github.com/mchlumsky/karl/internal/config"
	"github.com/mchlumsky/karl/internal/logging"
)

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
		{name: "unrelated flags are skipped", args: []string{"--verbose", "--api", "petstore"}, want: "petstore"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := preparseFlagValue(tt.args, "api"); got != tt.want {
				t.Errorf("preparseFlagValue(%v) = %q, want %q", tt.args, got, tt.want)
			}
		})
	}
}

func TestPreparseBoolFlag(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want bool
	}{
		{name: "present", args: []string{"--verbose"}, want: true},
		{name: "present after a subcommand", args: []string{"get-pet", "--verbose"}, want: true},
		{name: "joined true", args: []string{"--verbose=true"}, want: true},
		{name: "joined false", args: []string{"--verbose=false"}, want: false},
		{name: "absent", args: []string{"get-pet", "1"}, want: false},
		{name: "last occurrence wins", args: []string{"--verbose=false", "--verbose"}, want: true},
		{name: "terminator hides the flag", args: []string{"--", "--verbose"}, want: false},
		{name: "invalid joined value is ignored", args: []string{"--verbose=maybe"}, want: false},
		{name: "a value after the flag is not consumed", args: []string{"--verbose", "get-pet"}, want: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := preparseBoolFlag(tt.args, "verbose"); got != tt.want {
				t.Errorf("preparseBoolFlag(%v) = %v, want %v", tt.args, got, tt.want)
			}
		})
	}
}

func TestAPINameCompletions(t *testing.T) {
	cfg := &config.Config{APIs: []config.API{
		{Name: "acme", Spec: "/specs/p.json"},
		{Name: "openapi30", Spec: "/specs/o.yaml"},
	}}

	tests := []struct {
		name       string
		toComplete string
		want       []string
	}{
		{name: "empty prefix lists every API", toComplete: "", want: []string{"acme", "openapi30"}},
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

func TestOutputFormatCompletions(t *testing.T) {
	tests := []struct {
		name       string
		toComplete string
		want       []string
	}{
		{name: "empty prefix lists every format", toComplete: "", want: []string{"json", "yaml"}},
		{name: "prefix filters", toComplete: "j", want: []string{"json"}},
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

	t.Run("no declared APIs is an error", func(t *testing.T) {
		t.Chdir(t.TempDir())

		_, _, err := resolveSpecPath(config.Default(), "")
		if err == nil {
			t.Fatal("expected an error when no API is declared")
		}
		if !strings.Contains(err.Error(), "no APIs are declared") {
			t.Errorf("error %q should mention that no APIs are declared", err)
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

	t.Run("a stale entry is revalidated with conditional headers", func(t *testing.T) {
		t.Setenv(cache.EnvXDGCacheHome, t.TempDir())
		var requests int
		var gotIfNoneMatch string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests++
			gotIfNoneMatch = r.Header.Get("If-None-Match")
			if gotIfNoneMatch == `"v1"` {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("ETag", `"v1"`)
			_, _ = io.WriteString(w, remoteSpecYAML)
		}))
		t.Cleanup(srv.Close)

		api := &config.API{Name: "remote", Spec: srv.URL + "/openapi.yaml", CacheTTL: time.Hour}

		// First fetch: unconditional; caches the body and the ETag.
		doc, err := loadSpecDoc(context.Background(), api.Spec, api)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(doc.PathItems()) == 0 {
			t.Fatal("fetched spec yielded no path items")
		}

		// Age the cached entry past the TTL so the next load revalidates.
		p, err := cache.Path(api.Spec)
		if err != nil {
			t.Fatalf("resolving the cache path: %v", err)
		}
		past := time.Now().Add(-2 * time.Hour)
		if err := os.Chtimes(p, past, past); err != nil {
			t.Fatalf("aging the cache entry: %v", err)
		}

		// Second fetch: conditional; the server answers 304 and karl reuses the
		// cached bytes without transferring the body again.
		doc, err = loadSpecDoc(context.Background(), api.Spec, api)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if requests != 2 {
			t.Errorf("server received %d requests, want 2", requests)
		}
		if gotIfNoneMatch != `"v1"` {
			t.Errorf("revalidation sent If-None-Match %q, want %q", gotIfNoneMatch, `"v1"`)
		}
		if len(doc.PathItems()) == 0 {
			t.Error("revalidated spec yielded no path items")
		}
	})

	t.Run("a 304 with no cached entry falls back to a full fetch", func(t *testing.T) {
		t.Setenv(cache.EnvXDGCacheHome, t.TempDir())
		var requests int
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests++
			if r.Header.Get("If-None-Match") == `"v1"` {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("ETag", `"v1"`)
			_, _ = io.WriteString(w, remoteSpecYAML)
		}))
		t.Cleanup(srv.Close)

		api := &config.API{Name: "remote", Spec: srv.URL + "/openapi.yaml", CacheTTL: time.Hour}

		// First fetch caches the entry and the validators.
		if _, err := loadSpecDoc(context.Background(), api.Spec, api); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if requests != 1 {
			t.Fatalf("server received %d requests, want 1", requests)
		}

		// Remove the cached entry but leave the validators sidecar behind.
		p, err := cache.Path(api.Spec)
		if err != nil {
			t.Fatalf("resolving the cache path: %v", err)
		}
		if err := os.Remove(p); err != nil {
			t.Fatalf("removing the cached entry: %v", err)
		}

		// The server answers 304; with no entry to refresh, karl must fall back
		// to fetching the spec in full: one conditional request and one full.
		requests = 0
		doc, err := loadSpecDoc(context.Background(), api.Spec, api)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if requests != 2 {
			t.Errorf("server received %d requests, want 2", requests)
		}
		if len(doc.PathItems()) == 0 {
			t.Error("fallback fetch yielded no path items")
		}
	})
}
