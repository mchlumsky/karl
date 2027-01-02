package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const validConfig = `apiVersion: karl/v1alpha1
kind: Config
httpTimeout: 30s
`

// isolate runs the test in a fresh working directory with the configuration
// environment variables neutralised, so config discovery starts from a known
// state: no KARL_CONFIG, no XDG_CONFIG_HOME, and HOME pointing inside the
// temporary directory (so no user-global config exists either).
func isolate(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv(EnvConfigFile, "")
	t.Setenv(EnvXDGConfigHome, "")
	t.Setenv("HOME", dir)
	return dir
}

// writeFile writes content to path, creating parent directories as needed.
func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("creating directories for %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("writing %s: %v", path, err)
	}
}

func TestLoadDefaultsWhenNoConfigFile(t *testing.T) {
	isolate(t)

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.APIVersion != SupportedAPIVersion {
		t.Errorf("APIVersion = %q, want %q", cfg.APIVersion, SupportedAPIVersion)
	}
	if cfg.Kind != SupportedKind {
		t.Errorf("Kind = %q, want %q", cfg.Kind, SupportedKind)
	}
	if cfg.HTTPTimeout != DefaultHTTPTimeout {
		t.Errorf("HTTPTimeout = %v, want %v", cfg.HTTPTimeout, DefaultHTTPTimeout)
	}
	if cfg.HTTPTimeout != 30*time.Second {
		t.Errorf("HTTPTimeout = %v, want 30s", cfg.HTTPTimeout)
	}
}

func TestLoadProjectLocalConfig(t *testing.T) {
	dir := isolate(t)
	writeFile(t, filepath.Join(dir, ProjectConfigFile), "apiVersion: karl/v1alpha1\nkind: Config\nhttpTimeout: 5s\n")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.HTTPTimeout != 5*time.Second {
		t.Errorf("HTTPTimeout = %v, want 5s", cfg.HTTPTimeout)
	}
	if cfg.APIVersion != SupportedAPIVersion || cfg.Kind != SupportedKind {
		t.Errorf("cfg = %+v, want apiVersion/kind from the file", cfg)
	}
}

func TestLoadMissingHTTPTimeoutDefaults(t *testing.T) {
	dir := isolate(t)
	writeFile(t, filepath.Join(dir, ProjectConfigFile), "apiVersion: karl/v1alpha1\nkind: Config\n")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.HTTPTimeout != DefaultHTTPTimeout {
		t.Errorf("HTTPTimeout = %v, want the default %v", cfg.HTTPTimeout, DefaultHTTPTimeout)
	}
}

func TestDiscoverPathPrecedence(t *testing.T) {
	t.Run("KARL_CONFIG overrides everything", func(t *testing.T) {
		dir := isolate(t)
		xdg := filepath.Join(dir, "xdg")
		writeFile(t, filepath.Join(dir, ProjectConfigFile), validConfig)
		writeFile(t, filepath.Join(xdg, GlobalConfigDir, GlobalConfigFile), validConfig)
		envPath := filepath.Join(dir, "override.yaml")
		writeFile(t, envPath, validConfig)
		t.Setenv(EnvConfigFile, envPath)
		t.Setenv(EnvXDGConfigHome, xdg)

		got, err := DiscoverPath()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != envPath {
			t.Errorf("DiscoverPath = %q, want %q", got, envPath)
		}
	})

	t.Run("project-local beats XDG global", func(t *testing.T) {
		dir := isolate(t)
		xdg := filepath.Join(dir, "xdg")
		writeFile(t, filepath.Join(dir, ProjectConfigFile), validConfig)
		writeFile(t, filepath.Join(xdg, GlobalConfigDir, GlobalConfigFile), validConfig)
		t.Setenv(EnvXDGConfigHome, xdg)

		got, err := DiscoverPath()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != ProjectConfigFile {
			t.Errorf("DiscoverPath = %q, want the project-local file %q", got, ProjectConfigFile)
		}
	})

	t.Run("XDG global used when no project-local file", func(t *testing.T) {
		dir := isolate(t)
		xdg := filepath.Join(dir, "xdg")
		global := filepath.Join(xdg, GlobalConfigDir, GlobalConfigFile)
		writeFile(t, global, validConfig)
		t.Setenv(EnvXDGConfigHome, xdg)

		got, err := DiscoverPath()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != global {
			t.Errorf("DiscoverPath = %q, want %q", got, global)
		}
	})

	t.Run("XDG defaults to ~/.config when unset", func(t *testing.T) {
		dir := isolate(t)
		global := filepath.Join(dir, ".config", GlobalConfigDir, GlobalConfigFile)
		writeFile(t, global, validConfig)

		got, err := DiscoverPath()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != global {
			t.Errorf("DiscoverPath = %q, want %q", got, global)
		}
	})

	t.Run("empty when nothing exists", func(t *testing.T) {
		isolate(t)

		got, err := DiscoverPath()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != "" {
			t.Errorf("DiscoverPath = %q, want the empty string", got)
		}
	})

	t.Run("KARL_CONFIG pointing at a missing file is an error", func(t *testing.T) {
		dir := isolate(t)
		missing := filepath.Join(dir, "nope.yaml")
		t.Setenv(EnvConfigFile, missing)

		_, err := DiscoverPath()
		if err == nil {
			t.Fatal("expected an error for a missing KARL_CONFIG file")
		}
		if !strings.Contains(err.Error(), EnvConfigFile) {
			t.Errorf("error %q should mention %s", err, EnvConfigFile)
		}
	})

	t.Run("empty KARL_CONFIG is treated as unset", func(t *testing.T) {
		dir := isolate(t)
		writeFile(t, filepath.Join(dir, ProjectConfigFile), validConfig)
		t.Setenv(EnvConfigFile, "  ")

		got, err := DiscoverPath()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != ProjectConfigFile {
			t.Errorf("DiscoverPath = %q, want the project-local file %q", got, ProjectConfigFile)
		}
	})
}

func TestLoadRejectsBadConfig(t *testing.T) {
	tests := []struct {
		name        string
		content     string
		wantErrPart string
	}{
		{
			name:        "unknown apiVersion",
			content:     "apiVersion: karl/v1beta1\nkind: Config\n",
			wantErrPart: "karl/v1beta1",
		},
		{
			name:        "missing apiVersion",
			content:     "kind: Config\nhttpTimeout: 5s\n",
			wantErrPart: "apiVersion",
		},
		{
			name:        "missing kind",
			content:     "apiVersion: karl/v1alpha1\nhttpTimeout: 5s\n",
			wantErrPart: "kind",
		},
		{
			name:        "empty kind",
			content:     "apiVersion: karl/v1alpha1\nkind: \"\"\n",
			wantErrPart: "kind",
		},
		{
			name:        "empty apiVersion",
			content:     "apiVersion: \"\"\nkind: Config\n",
			wantErrPart: "apiVersion",
		},
		{
			name:        "unknown kind",
			content:     "apiVersion: karl/v1alpha1\nkind: Deployment\n",
			wantErrPart: "kind",
		},
		{
			name:        "unknown field",
			content:     "apiVersion: karl/v1alpha1\nkind: Config\nbogus: 1\n",
			wantErrPart: `unknown field "bogus" in karl.yaml (supported fields: apiVersion, kind, httpTimeout, apis)`,
		},
		{
			name:        "multiple unknown fields",
			content:     "apiVersion: karl/v1alpha1\nkind: Config\nzul: 1\nbogus: 2\n",
			wantErrPart: `unknown fields "bogus", "zul" in karl.yaml`,
		},
		{
			name:        "unknown field with different casing",
			content:     "apiVersion: karl/v1alpha1\nkind: Config\nBogus: 1\n",
			wantErrPart: `unknown field "bogus"`,
		},
		{
			name:        "unknown nested field",
			content:     "apiVersion: karl/v1alpha1\nkind: Config\nhttpTimeout:\n  nested: x\n",
			wantErrPart: `unknown field "httptimeout.nested"`,
		},
		{
			name:        "malformed httpTimeout",
			content:     "apiVersion: karl/v1alpha1\nkind: Config\nhttpTimeout: abc\n",
			wantErrPart: "httpTimeout",
		},
		{
			name:        "non-string httpTimeout",
			content:     "apiVersion: karl/v1alpha1\nkind: Config\nhttpTimeout: 30\n",
			wantErrPart: "httpTimeout",
		},
		{
			name:        "negative httpTimeout",
			content:     "apiVersion: karl/v1alpha1\nkind: Config\nhttpTimeout: -5s\n",
			wantErrPart: "negative",
		},
		{
			name:        "removed logLevel key",
			content:     "apiVersion: karl/v1alpha1\nkind: Config\nlogLevel: info\n",
			wantErrPart: `unknown field "loglevel"`,
		},
		{
			name:        "duplicate keys",
			content:     "apiVersion: karl/v1alpha1\napiVersion: karl/v1alpha1\nkind: Config\n",
			wantErrPart: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := isolate(t)
			path := filepath.Join(dir, ProjectConfigFile)
			writeFile(t, path, tt.content)

			cfg, err := Load()
			if err == nil {
				t.Fatalf("expected an error, got cfg %+v", cfg)
			}
			if tt.wantErrPart != "" && !strings.Contains(err.Error(), tt.wantErrPart) {
				t.Errorf("error %q should contain %q", err, tt.wantErrPart)
			}
		})
	}
}

func TestLookupAPI(t *testing.T) {
	cfg := &Config{APIs: []API{
		{Name: "petstore2", Spec: "/specs/swagger.json"},
		{Name: "petstore3", Spec: "/specs/openapi.yaml"},
	}}

	t.Run("found", func(t *testing.T) {
		api, err := cfg.LookupAPI("petstore3")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if api.Name != "petstore3" || api.Spec != "/specs/openapi.yaml" {
			t.Errorf("LookupAPI = %+v, want the petstore3 entry", api)
		}
	})

	t.Run("unknown name is an error listing the available names", func(t *testing.T) {
		_, err := cfg.LookupAPI("nope")
		if err == nil {
			t.Fatal("expected an error for an unknown name")
		}
		if !strings.Contains(err.Error(), "petstore2") || !strings.Contains(err.Error(), "petstore3") {
			t.Errorf("error %q should mention the available API names", err)
		}
	})

	t.Run("empty list is an error", func(t *testing.T) {
		empty := &Config{}
		if _, err := empty.LookupAPI("petstore"); err == nil {
			t.Fatal("expected an error when no APIs are declared")
		}
	})
}

func TestLoadFileMissing(t *testing.T) {
	isolate(t)

	_, err := LoadFile(filepath.Join(t.TempDir(), "missing.yaml"))
	if err == nil {
		t.Fatal("expected an error for a missing file")
	}
}

func TestLoadAPIs(t *testing.T) {
	spec := "openapi: 3.0.0\ninfo:\n  title: t\n"

	t.Run("absent leaves APIs empty", func(t *testing.T) {
		dir := isolate(t)
		writeFile(t, filepath.Join(dir, ProjectConfigFile), validConfig)

		cfg, err := Load()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(cfg.APIs) != 0 {
			t.Errorf("APIs = %+v, want none", cfg.APIs)
		}
	})

	t.Run("empty list leaves APIs empty", func(t *testing.T) {
		dir := isolate(t)
		writeFile(t, filepath.Join(dir, ProjectConfigFile), "apiVersion: karl/v1alpha1\nkind: Config\napis: []\n")

		cfg, err := Load()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(cfg.APIs) != 0 {
			t.Errorf("APIs = %+v, want none", cfg.APIs)
		}
	})

	t.Run("relative specs resolve against the configuration directory", func(t *testing.T) {
		dir := isolate(t)
		// The configuration lives in a subdirectory; a relative spec must
		// resolve against that subdirectory, not the working directory.
		cfgDir := filepath.Join(dir, "cfg")
		writeFile(t, filepath.Join(cfgDir, "swagger.json"), `{"swagger":"2.0"}`)
		writeFile(t, filepath.Join(dir, "specs", "openapi.yaml"), spec)
		writeFile(t, filepath.Join(cfgDir, ProjectConfigFile), "apiVersion: karl/v1alpha1\nkind: Config\napis:\n  - name: petstore2\n    spec: ./swagger.json\n  - name: petstore3\n    spec: ../specs/openapi.yaml\n")
		t.Setenv(EnvConfigFile, filepath.Join(cfgDir, ProjectConfigFile))

		cfg, err := Load()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(cfg.APIs) != 2 {
			t.Fatalf("len(APIs) = %d, want 2", len(cfg.APIs))
		}
		want := []API{
			{Name: "petstore2", Spec: filepath.Join(cfgDir, "swagger.json")},
			{Name: "petstore3", Spec: filepath.Join(dir, "specs", "openapi.yaml")},
		}
		for i, w := range want {
			if cfg.APIs[i].Name != w.Name || cfg.APIs[i].Spec != w.Spec {
				t.Errorf("APIs[%d] = %+v, want %+v", i, cfg.APIs[i], w)
			}
		}
	})

	t.Run("absolute specs are used unchanged", func(t *testing.T) {
		dir := isolate(t)
		specPath := filepath.Join(t.TempDir(), "openapi.yaml")
		writeFile(t, specPath, spec)
		writeFile(t, filepath.Join(dir, ProjectConfigFile), "apiVersion: karl/v1alpha1\nkind: Config\napis:\n  - name: petstore\n    spec: "+specPath+"\n")

		cfg, err := Load()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(cfg.APIs) != 1 {
			t.Fatalf("len(APIs) = %d, want 1", len(cfg.APIs))
		}
		if cfg.APIs[0].Spec != specPath {
			t.Errorf("Spec = %q, want %q", cfg.APIs[0].Spec, specPath)
		}
	})

	t.Run("baseURL is stored when declared", func(t *testing.T) {
		dir := isolate(t)
		writeFile(t, filepath.Join(dir, "openapi.yaml"), spec)
		writeFile(t, filepath.Join(dir, ProjectConfigFile), "apiVersion: karl/v1alpha1\nkind: Config\napis:\n  - name: petstore\n    spec: ./openapi.yaml\n    baseURL: https://api.example.com/v1\n")

		cfg, err := Load()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(cfg.APIs) != 1 {
			t.Fatalf("len(APIs) = %d, want 1", len(cfg.APIs))
		}
		if cfg.APIs[0].BaseURL != "https://api.example.com/v1" {
			t.Errorf("BaseURL = %q, want %q", cfg.APIs[0].BaseURL, "https://api.example.com/v1")
		}
	})

	t.Run("scheme-less baseURL gets an http scheme", func(t *testing.T) {
		dir := isolate(t)
		writeFile(t, filepath.Join(dir, "openapi.yaml"), spec)
		writeFile(t, filepath.Join(dir, ProjectConfigFile), "apiVersion: karl/v1alpha1\nkind: Config\napis:\n  - name: petstore\n    spec: ./openapi.yaml\n    baseURL: api.example.com\n")

		cfg, err := Load()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(cfg.APIs) != 1 {
			t.Fatalf("len(APIs) = %d, want 1", len(cfg.APIs))
		}
		if cfg.APIs[0].BaseURL != "http://api.example.com" {
			t.Errorf("BaseURL = %q, want %q", cfg.APIs[0].BaseURL, "http://api.example.com")
		}
	})

	t.Run("absent baseURL leaves it empty", func(t *testing.T) {
		dir := isolate(t)
		writeFile(t, filepath.Join(dir, "openapi.yaml"), spec)
		writeFile(t, filepath.Join(dir, ProjectConfigFile), "apiVersion: karl/v1alpha1\nkind: Config\napis:\n  - name: petstore\n    spec: ./openapi.yaml\n")

		cfg, err := Load()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(cfg.APIs) != 1 {
			t.Fatalf("len(APIs) = %d, want 1", len(cfg.APIs))
		}
		if cfg.APIs[0].BaseURL != "" {
			t.Errorf("BaseURL = %q, want empty", cfg.APIs[0].BaseURL)
		}
	})
}

func TestLoadCacheTTL(t *testing.T) {
	tests := []struct {
		name  string
		entry string // the cacheTTL line of the API entry; empty means absent
		want  time.Duration
	}{
		{name: "absent defaults to one hour", entry: "", want: DefaultCacheTTL},
		{name: "explicit hours", entry: "cacheTTL: 1h30m", want: 90 * time.Minute},
		{name: "explicit seconds", entry: "cacheTTL: 45s", want: 45 * time.Second},
		{name: "zero disables caching", entry: "cacheTTL: 0s", want: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := isolate(t)
			content := "apiVersion: karl/v1alpha1\nkind: Config\napis:\n  - name: petstore\n    spec: https://api.example.com/openapi.yaml\n"
			if tt.entry != "" {
				content += "    " + tt.entry + "\n"
			}
			writeFile(t, filepath.Join(dir, ProjectConfigFile), content)

			cfg, err := Load()
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(cfg.APIs) != 1 {
				t.Fatalf("len(APIs) = %d, want 1", len(cfg.APIs))
			}
			if cfg.APIs[0].CacheTTL != tt.want {
				t.Errorf("CacheTTL = %v, want %v", cfg.APIs[0].CacheTTL, tt.want)
			}
		})
	}

	t.Run("each entry is defaulted independently", func(t *testing.T) {
		dir := isolate(t)
		writeFile(t, filepath.Join(dir, ProjectConfigFile), "apiVersion: karl/v1alpha1\nkind: Config\napis:\n  - name: petstore\n    spec: https://api.example.com/openapi.yaml\n    cacheTTL: 10m\n  - name: other\n    spec: https://other.example.com/openapi.yaml\n")

		cfg, err := Load()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(cfg.APIs) != 2 {
			t.Fatalf("len(APIs) = %d, want 2", len(cfg.APIs))
		}
		if cfg.APIs[0].CacheTTL != 10*time.Minute {
			t.Errorf("APIs[0].CacheTTL = %v, want 10m", cfg.APIs[0].CacheTTL)
		}
		if cfg.APIs[1].CacheTTL != DefaultCacheTTL {
			t.Errorf("APIs[1].CacheTTL = %v, want %v", cfg.APIs[1].CacheTTL, DefaultCacheTTL)
		}
	})
}

func TestLoadInject(t *testing.T) {
	spec := "openapi: 3.0.0\ninfo:\n  title: t\n"

	t.Run("string command becomes a shell invocation", func(t *testing.T) {
		dir := isolate(t)
		writeFile(t, filepath.Join(dir, "openapi.yaml"), spec)
		writeFile(t, filepath.Join(dir, ProjectConfigFile), "apiVersion: karl/v1alpha1\nkind: Config\napis:\n  - name: petstore\n    spec: ./openapi.yaml\n    inject:\n      - command: \"echo a,b\"\n        name: Authorization\n        sensitive: true\n")

		cfg, err := Load()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(cfg.APIs) != 1 {
			t.Fatalf("APIs = %+v, want one entry", cfg.APIs)
		}
		if len(cfg.APIs[0].Inject) != 1 {
			t.Fatalf("Inject = %+v, want one rule", cfg.APIs[0].Inject)
		}
		rule := cfg.APIs[0].Inject[0]
		// The string form must survive intact: no comma splitting, no
		// word splitting; it is handed to the shell verbatim.
		want := []string{"sh", "-c", "echo a,b"}
		if got := rule.Command; !slices.Equal(got, want) {
			t.Errorf("Command = %v, want %v", got, want)
		}
		if rule.Into != "header" {
			t.Errorf("Into = %q, want header (the default)", rule.Into)
		}
		if rule.Name != "Authorization" {
			t.Errorf("Name = %q, want Authorization", rule.Name)
		}
		if !rule.Sensitive {
			t.Error("Sensitive = false, want true")
		}
	})

	t.Run("list command is used as argv as-is", func(t *testing.T) {
		dir := isolate(t)
		writeFile(t, filepath.Join(dir, "openapi.yaml"), spec)
		writeFile(t, filepath.Join(dir, ProjectConfigFile), "apiVersion: karl/v1alpha1\nkind: Config\napis:\n  - name: petstore\n    spec: ./openapi.yaml\n    inject:\n      - command: [\"echo\", \"token\"]\n        into: header\n        name: X-Token\n")

		cfg, err := Load()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(cfg.APIs) != 1 || len(cfg.APIs[0].Inject) != 1 {
			t.Fatalf("APIs = %+v, want one entry with one rule", cfg.APIs)
		}
		rule := cfg.APIs[0].Inject[0]
		if got := rule.Command; !slices.Equal(got, []string{"echo", "token"}) {
			t.Errorf("Command = %v, want [echo token]", got)
		}
		if rule.Into != "header" {
			t.Errorf("Into = %q, want header", rule.Into)
		}
		if rule.Name != "X-Token" {
			t.Errorf("Name = %q, want X-Token", rule.Name)
		}
		if rule.Sensitive {
			t.Error("Sensitive = true, want false when absent")
		}
	})

	t.Run("into: query is accepted", func(t *testing.T) {
		dir := isolate(t)
		writeFile(t, filepath.Join(dir, "openapi.yaml"), spec)
		writeFile(t, filepath.Join(dir, ProjectConfigFile), "apiVersion: karl/v1alpha1\nkind: Config\napis:\n  - name: petstore\n    spec: ./openapi.yaml\n    inject:\n      - command: \"echo acme\"\n        into: QUERY\n        name: tenant\n")

		cfg, err := Load()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(cfg.APIs) != 1 || len(cfg.APIs[0].Inject) != 1 {
			t.Fatalf("APIs = %+v, want one entry with one rule", cfg.APIs)
		}
		rule := cfg.APIs[0].Inject[0]
		// The into value is normalized to lower case at load time.
		if rule.Into != "query" {
			t.Errorf("Into = %q, want query", rule.Into)
		}
		if rule.Name != "tenant" {
			t.Errorf("Name = %q, want tenant", rule.Name)
		}
	})
}

func TestLoadRejectsBadAPIs(t *testing.T) {
	spec := "openapi: 3.0.0\ninfo:\n  title: t\n"

	tests := []struct {
		name        string
		content     string
		setupSpecs  bool // write the referenced spec files next to the config
		wantErrPart string
	}{
		{
			name:        "missing name",
			content:     "apiVersion: karl/v1alpha1\nkind: Config\napis:\n  - spec: ./openapi.yaml\n",
			setupSpecs:  true,
			wantErrPart: "missing name",
		},
		{
			name:        "empty name",
			content:     "apiVersion: karl/v1alpha1\nkind: Config\napis:\n  - name: \"\"\n    spec: ./openapi.yaml\n",
			setupSpecs:  true,
			wantErrPart: "missing name",
		},
		{
			name:        "missing spec",
			content:     "apiVersion: karl/v1alpha1\nkind: Config\napis:\n  - name: petstore\n",
			wantErrPart: "missing spec",
		},
		{
			name:        "empty spec",
			content:     "apiVersion: karl/v1alpha1\nkind: Config\napis:\n  - name: petstore\n    spec: \"\"\n",
			wantErrPart: "missing spec",
		},
		{
			name:        "file:// spec is not supported",
			content:     "apiVersion: karl/v1alpha1\nkind: Config\napis:\n  - name: petstore\n    spec: file://./openapi.yaml\n",
			setupSpecs:  true,
			wantErrPart: "remote specs must be http or https",
		},
		{
			name:        "ftp:// spec is not supported",
			content:     "apiVersion: karl/v1alpha1\nkind: Config\napis:\n  - name: petstore\n    spec: ftp://example.com/openapi.yaml\n",
			wantErrPart: "remote specs must be http or https",
		},
		{
			name:        "spec URL without a host is not supported",
			content:     "apiVersion: karl/v1alpha1\nkind: Config\napis:\n  - name: petstore\n    spec: http://\n",
			wantErrPart: "remote specs must be http or https",
		},
		{
			name:        "missing spec file",
			content:     "apiVersion: karl/v1alpha1\nkind: Config\napis:\n  - name: petstore\n    spec: ./openapi.yaml\n",
			wantErrPart: "does not exist",
		},
		{
			name:        "unknown field in an API entry",
			content:     "apiVersion: karl/v1alpha1\nkind: Config\napis:\n  - name: petstore\n    spec: ./openapi.yaml\n    bogus: 1\n",
			setupSpecs:  true,
			wantErrPart: "invalid keys",
		},
		{
			name:        "invalid baseURL",
			content:     "apiVersion: karl/v1alpha1\nkind: Config\napis:\n  - name: petstore\n    spec: ./openapi.yaml\n    baseURL: \"not a url\"\n",
			setupSpecs:  true,
			wantErrPart: "invalid baseURL",
		},
		{
			name:        "baseURL without a host",
			content:     "apiVersion: karl/v1alpha1\nkind: Config\napis:\n  - name: petstore\n    spec: ./openapi.yaml\n    baseURL: \"https://\"\n",
			setupSpecs:  true,
			wantErrPart: "invalid baseURL",
		},
		{
			name:        "negative cacheTTL",
			content:     "apiVersion: karl/v1alpha1\nkind: Config\napis:\n  - name: petstore\n    spec: ./openapi.yaml\n    cacheTTL: -5s\n",
			setupSpecs:  true,
			wantErrPart: "must not be negative",
		},
		{
			name:        "non-string cacheTTL",
			content:     "apiVersion: karl/v1alpha1\nkind: Config\napis:\n  - name: petstore\n    spec: ./openapi.yaml\n    cacheTTL: 3600\n",
			setupSpecs:  true,
			wantErrPart: "duration string",
		},
		{
			name:        "malformed cacheTTL",
			content:     "apiVersion: karl/v1alpha1\nkind: Config\napis:\n  - name: petstore\n    spec: ./openapi.yaml\n    cacheTTL: abc\n",
			setupSpecs:  true,
			wantErrPart: "invalid duration",
		},
		{
			name:        "API entry is not a map",
			content:     "apiVersion: karl/v1alpha1\nkind: Config\napis:\n  - just-a-string\n",
			wantErrPart: "expected a map or struct",
		},
		{
			name:        "apis is not a list",
			content:     "apiVersion: karl/v1alpha1\nkind: Config\napis: not-a-list\n",
			wantErrPart: "",
		},
		{
			name:        "inject rule missing command",
			content:     "apiVersion: karl/v1alpha1\nkind: Config\napis:\n  - name: petstore\n    spec: ./openapi.yaml\n    inject:\n      - name: Authorization\n",
			setupSpecs:  true,
			wantErrPart: "missing command",
		},
		{
			name:        "inject rule with empty command string",
			content:     "apiVersion: karl/v1alpha1\nkind: Config\napis:\n  - name: petstore\n    spec: ./openapi.yaml\n    inject:\n      - command: \"\"\n        name: Authorization\n",
			setupSpecs:  true,
			wantErrPart: "missing command",
		},
		{
			name:        "inject rule missing name",
			content:     "apiVersion: karl/v1alpha1\nkind: Config\napis:\n  - name: petstore\n    spec: ./openapi.yaml\n    inject:\n      - command: \"echo t\"\n",
			setupSpecs:  true,
			wantErrPart: "missing name",
		},
		{
			name:        "inject rule with unsupported into",
			content:     "apiVersion: karl/v1alpha1\nkind: Config\napis:\n  - name: petstore\n    spec: ./openapi.yaml\n    inject:\n      - command: \"echo t\"\n        into: bogus\n        name: Authorization\n",
			setupSpecs:  true,
			wantErrPart: "unsupported into",
		},
		{
			name:        "inject rule with not-yet-supported into",
			content:     "apiVersion: karl/v1alpha1\nkind: Config\napis:\n  - name: petstore\n    spec: ./openapi.yaml\n    inject:\n      - command: \"echo t\"\n        into: path\n        name: tenant\n",
			setupSpecs:  true,
			wantErrPart: "unsupported into",
		},
		{
			name:        "inject rule with whitespace in name",
			content:     "apiVersion: karl/v1alpha1\nkind: Config\napis:\n  - name: petstore\n    spec: ./openapi.yaml\n    inject:\n      - command: \"echo t\"\n        name: \"X Token\"\n",
			setupSpecs:  true,
			wantErrPart: "whitespace",
		},
		{
			name:        "unknown field in an inject entry",
			content:     "apiVersion: karl/v1alpha1\nkind: Config\napis:\n  - name: petstore\n    spec: ./openapi.yaml\n    inject:\n      - command: \"echo t\"\n        name: Authorization\n        bogus: 1\n",
			setupSpecs:  true,
			wantErrPart: "invalid keys",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := isolate(t)
			if tt.setupSpecs {
				writeFile(t, filepath.Join(dir, "openapi.yaml"), spec)
			}
			writeFile(t, filepath.Join(dir, ProjectConfigFile), tt.content)

			_, err := Load()
			if err == nil {
				t.Fatal("expected an error, got nil")
			}
			if tt.wantErrPart != "" && !strings.Contains(err.Error(), tt.wantErrPart) {
				t.Errorf("error %q should contain %q", err, tt.wantErrPart)
			}
		})
	}
}

func TestLoadFileAcceptsRemoteSpecURL(t *testing.T) {
	tests := []struct {
		name string
		url  string
	}{
		{"https URL", "https://api.example.com/openapi.yaml"},
		{"http URL", "http://api.example.com/openapi.yaml"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, ProjectConfigFile)
			writeFile(t, path, "apiVersion: karl/v1alpha1\nkind: Config\napis:\n  - name: petstore\n    spec: "+tt.url+"\n")

			cfg, err := LoadFile(path)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(cfg.APIs) != 1 {
				t.Fatalf("APIs = %+v, want one entry", cfg.APIs)
			}
			// The URL spec is kept as declared: no path resolution applies.
			if cfg.APIs[0].Spec != tt.url {
				t.Errorf("Spec = %q, want %q", cfg.APIs[0].Spec, tt.url)
			}
		})
	}
}

func TestLoadFileAcceptsAPIsInSubdirectoryConfig(t *testing.T) {
	dir := t.TempDir()
	specPath := filepath.Join(dir, "openapi.yaml")
	writeFile(t, specPath, "openapi: 3.0.0\ninfo:\n  title: t\n")

	// LoadFile resolves relative spec paths against the directory of the
	// file passed in, even when it is not the working-directory config.
	path := filepath.Join(dir, "custom.yaml")
	writeFile(t, path, "apiVersion: karl/v1alpha1\nkind: Config\napis:\n  - name: petstore\n    spec: ./openapi.yaml\n")

	cfg, err := LoadFile(path)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(cfg.APIs) != 1 || cfg.APIs[0].Spec != specPath {
		t.Errorf("APIs = %+v, want one entry with spec %q", cfg.APIs, specPath)
	}
}

func TestLoadFileAcceptsExplicitPath(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "custom.yaml")
	writeFile(t, path, "apiVersion: karl/v1alpha1\nkind: Config\nhttpTimeout: 90s\n")

	cfg, err := LoadFile(path)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.HTTPTimeout != 90*time.Second {
		t.Errorf("HTTPTimeout = %v, want 90s", cfg.HTTPTimeout)
	}
}

func TestLoadCommandTemplates(t *testing.T) {
	spec := "openapi: 3.0.0\ninfo:\n  title: t\n"

	t.Run("commandTemplate and commands load", func(t *testing.T) {
		dir := isolate(t)
		writeFile(t, filepath.Join(dir, "openapi.yaml"), spec)
		writeFile(t, filepath.Join(dir, ProjectConfigFile), "apiVersion: karl/v1alpha1\nkind: Config\napis:\n  - name: petstore\n    spec: ./openapi.yaml\n    commandTemplate: \"{{ kebab .OperationID }}\"\n    commands:\n      - operationId: getPetById\n        template: \"pet-get\"\n")

		cfg, err := Load()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(cfg.APIs) != 1 {
			t.Fatalf("APIs = %+v, want one entry", cfg.APIs)
		}
		if got := cfg.APIs[0].CommandTemplate; got != "{{ kebab .OperationID }}" {
			t.Errorf("CommandTemplate = %q, want %q", got, "{{ kebab .OperationID }}")
		}
		overrides := cfg.APIs[0].CommandOverrideMap()
		if got := overrides["getPetById"]; got != "pet-get" {
			t.Errorf("CommandOverrideMap()[getPetById] = %q, want %q", got, "pet-get")
		}
	})

	t.Run("no templates is valid", func(t *testing.T) {
		dir := isolate(t)
		writeFile(t, filepath.Join(dir, "openapi.yaml"), spec)
		writeFile(t, filepath.Join(dir, ProjectConfigFile), "apiVersion: karl/v1alpha1\nkind: Config\napis:\n  - name: petstore\n    spec: ./openapi.yaml\n")

		cfg, err := Load()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cfg.APIs[0].CommandTemplate != "" || len(cfg.APIs[0].Commands) != 0 {
			t.Errorf("expected no templates, got %+v", cfg.APIs[0])
		}
	})

	t.Run("invalid commandTemplate is rejected", func(t *testing.T) {
		dir := isolate(t)
		writeFile(t, filepath.Join(dir, "openapi.yaml"), spec)
		writeFile(t, filepath.Join(dir, ProjectConfigFile), "apiVersion: karl/v1alpha1\nkind: Config\napis:\n  - name: petstore\n    spec: ./openapi.yaml\n    commandTemplate: \"{{ .OperationID\"\n")

		_, err := Load()
		if err == nil || !strings.Contains(err.Error(), "invalid commandTemplate") {
			t.Fatalf("Load() = %v, want an invalid commandTemplate error", err)
		}
	})

	t.Run("whitespace-only commandTemplate is rejected", func(t *testing.T) {
		dir := isolate(t)
		writeFile(t, filepath.Join(dir, "openapi.yaml"), spec)
		writeFile(t, filepath.Join(dir, ProjectConfigFile), "apiVersion: karl/v1alpha1\nkind: Config\napis:\n  - name: petstore\n    spec: ./openapi.yaml\n    commandTemplate: \"   \"\n")

		_, err := Load()
		if err == nil || !strings.Contains(err.Error(), "empty or whitespace-only") {
			t.Fatalf("Load() = %v, want an empty-or-whitespace-only error", err)
		}
	})

	t.Run("override missing operationId is rejected", func(t *testing.T) {
		dir := isolate(t)
		writeFile(t, filepath.Join(dir, "openapi.yaml"), spec)
		writeFile(t, filepath.Join(dir, ProjectConfigFile), "apiVersion: karl/v1alpha1\nkind: Config\napis:\n  - name: petstore\n    spec: ./openapi.yaml\n    commands:\n      - template: \"pet-get\"\n")

		_, err := Load()
		if err == nil || !strings.Contains(err.Error(), "missing operationId") {
			t.Fatalf("Load() = %v, want a missing-operationId error", err)
		}
	})

	t.Run("override missing template is rejected", func(t *testing.T) {
		dir := isolate(t)
		writeFile(t, filepath.Join(dir, "openapi.yaml"), spec)
		writeFile(t, filepath.Join(dir, ProjectConfigFile), "apiVersion: karl/v1alpha1\nkind: Config\napis:\n  - name: petstore\n    spec: ./openapi.yaml\n    commands:\n      - operationId: getPetById\n")

		_, err := Load()
		if err == nil || !strings.Contains(err.Error(), "missing template") {
			t.Fatalf("Load() = %v, want a missing-template error", err)
		}
	})

	t.Run("override with invalid template is rejected", func(t *testing.T) {
		dir := isolate(t)
		writeFile(t, filepath.Join(dir, "openapi.yaml"), spec)
		writeFile(t, filepath.Join(dir, ProjectConfigFile), "apiVersion: karl/v1alpha1\nkind: Config\napis:\n  - name: petstore\n    spec: ./openapi.yaml\n    commands:\n      - operationId: getPetById\n        template: \"pet-get{{\"\n")

		_, err := Load()
		if err == nil || !strings.Contains(err.Error(), "invalid template") {
			t.Fatalf("Load() = %v, want an invalid-template error", err)
		}
	})
}
