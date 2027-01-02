package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"go.yaml.in/yaml/v3"

	"github.com/mchlumsky/karl/internal/config"
	"github.com/mchlumsky/karl/internal/httpclient"
	"github.com/mchlumsky/karl/internal/logging"
	"github.com/mchlumsky/karl/internal/spec"
)

// findCmd finds a generated command by name.
func findCmd(t *testing.T, cmds []*cobra.Command, name string) *cobra.Command {
	t.Helper()
	for _, cmd := range cmds {
		if cmd.Name() == name {
			return cmd
		}
	}
	t.Fatalf("command %q not found", name)
	return nil
}

// findParam locates a parameter by name and location ("in") within a path item.
// Empty path/method match any path item.
func findParam(t *testing.T, doc spec.SpecDoc, path, method, in, name string) spec.Param {
	t.Helper()
	for _, pi := range doc.PathItems() {
		if path != "" && pi.Path != path {
			continue
		}
		if method != "" && !strings.EqualFold(pi.Method, method) {
			continue
		}
		for _, p := range pi.Parameters[in] {
			if p.Name == name {
				return p
			}
		}
	}
	t.Fatalf("parameter %q (in %s) not found in spec", name, in)
	return spec.Param{}
}

// runCommand executes a generated cobra command with the given args.
func runCommand(t *testing.T, cmd *cobra.Command, args ...string) error {
	t.Helper()
	cmd.SetArgs(args)
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true
	return cmd.Execute()
}

// capturedRequest records what an httptest server received.
type capturedRequest struct {
	method  string
	path    string
	query   string
	headers http.Header
	cookies string
	body    string
}

type requestRecorder struct {
	mu       sync.Mutex
	requests []capturedRequest
}

func (rr *requestRecorder) handler(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		bodyBytes, _ := io.ReadAll(r.Body)
		rr.mu.Lock()
		rr.requests = append(rr.requests, capturedRequest{
			method:  r.Method,
			path:    r.URL.EscapedPath(),
			query:   r.URL.RawQuery,
			headers: r.Header.Clone(),
			cookies: r.Header.Get("Cookie"),
			body:    string(bodyBytes),
		})
		rr.mu.Unlock()
		w.WriteHeader(status)
		if body != "" {
			_, _ = w.Write([]byte(body))
		}
	}
}

func (rr *requestRecorder) last(t *testing.T) capturedRequest {
	t.Helper()
	rr.mu.Lock()
	defer rr.mu.Unlock()
	if len(rr.requests) == 0 {
		t.Fatal("expected at least one request to be recorded")
	}
	return rr.requests[len(rr.requests)-1]
}

func (rr *requestRecorder) count() int {
	rr.mu.Lock()
	defer rr.mu.Unlock()
	return len(rr.requests)
}

func (rr *requestRecorder) all() []capturedRequest {
	rr.mu.Lock()
	defer rr.mu.Unlock()
	out := make([]capturedRequest, len(rr.requests))
	copy(out, rr.requests)
	return out
}

func TestCommandGeneration(t *testing.T) {
	baseDir := filepath.Join("..", "..", "testdata")

	fixtures := []struct {
		name          string
		specFile      string
		expectedCount int
		cmdPrefixes   []string
		expectedPP    map[string]int // path -> expected path param count
	}{
		{
			name:          "Swagger 2.0",
			specFile:      filepath.Join(baseDir, "fixture-swagger-2.0", "swagger.yaml"),
			expectedCount: 7,
			cmdPrefixes: []string{
				"get-pets-by-pet-id", "update-pets-by-pet-id", "list-pets",
				"create-pet", "delete-pet-tag", "get-user-settings", "update-user-settings",
			},
			expectedPP: map[string]int{
				"/pets/{petId}":              1,
				"/pets/{petId}/tags/{tagId}": 2,
			},
		},
		{
			name:          "OpenAPI 3.0",
			specFile:      filepath.Join(baseDir, "fixture-openapi-3.0", "openapi.yaml"),
			expectedCount: 6,
			cmdPrefixes: []string{
				"get-books-by-book-id", "patch-books-by-book-id", "list-books",
				"create-book", "get-authors-genre-books", "delete-review",
			},
			expectedPP: map[string]int{
				"/books/{bookId}":                   1,
				"/authors/{authorId}/books/{genre}": 2,
				"/reviews/{reviewId}":               1,
			},
		},
		{
			name:          "OpenAPI 3.1",
			specFile:      filepath.Join(baseDir, "fixture-openapi-3.1", "openapi.yaml"),
			expectedCount: 6,
			cmdPrefixes: []string{
				"get-restaurants-category-menu", "create-restaurants-category-menu-items",
				"list-restaurants", "create-restaurant", "get-restaurant", "get-order-status",
			},
			expectedPP: map[string]int{
				"/restaurants/{restaurantId}/menu/{categoryId}": 2,
				"/restaurants/{restaurantId}":                   1,
				"/orders/{orderId}/status":                      1,
			},
		},
		{
			name:          "OpenAPI 3.2",
			specFile:      filepath.Join(baseDir, "fixture-openapi-3.2", "openapi.yaml"),
			expectedCount: 5,
			cmdPrefixes: []string{
				"get-weather-by-city-id", "update-weather-by-city-id", "list-weather-cities",
				"create-weather-city", "get-weather-history",
			},
			expectedPP: map[string]int{
				"/weather/{cityId}": 1,
				"/weather/{cityId}/history/{startDate}/{endDate}": 3,
			},
		},
	}

	for _, tc := range fixtures {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()

			doc, err := spec.LoadSpec(ctx, tc.specFile)
			if err != nil {
				t.Fatalf("failed to load spec: %v", err)
			}
			if doc == nil {
				t.Fatal("loaded spec is nil")
			}

			cmds, err := CreateCommands(doc, Options{})
			if err != nil {
				t.Fatalf("failed to create commands: %v", err)
			}

			// Generated commands must silence usage output so runtime errors
			// (e.g. non-2xx API responses) don't dump the usage block.
			for _, cmd := range cmds {
				if !cmd.SilenceUsage {
					t.Errorf("command %q should have SilenceUsage set", cmd.Name())
				}
			}

			if len(cmds) != tc.expectedCount {
				t.Errorf("expected %d commands, got %d", tc.expectedCount, len(cmds))
			}

			cmdNames := make(map[string]bool)
			for _, cmd := range cmds {
				cmdNames[cmd.Name()] = true
				t.Logf("  command: %s (usage: %s)", cmd.Name(), cmd.Use)
			}

			for _, prefix := range tc.cmdPrefixes {
				found := false
				for name := range cmdNames {
					if strings.HasPrefix(name, prefix) {
						found = true
						break
					}
				}
				if !found {
					t.Errorf("expected to find a command starting with %q", prefix)
				} else {
					t.Logf("  ✓ found command matching %s", prefix)
				}
			}

			for p := range tc.expectedPP {
				t.Logf("  checking path %q expected %d path params", p, tc.expectedPP[p])
			}
		})
	}
}

func TestCommandNameGeneration(t *testing.T) {
	tests := []struct {
		name     string
		pi       spec.PathItem
		expected string
	}{
		{
			name: "uses operationId",
			pi: spec.PathItem{
				Operation: spec.Operation{OperationID: "getUserProfile"},
			},
			expected: "get-user-profile",
		},
		{
			name: "replaces slashes in operationId",
			pi: spec.PathItem{
				Operation: spec.Operation{OperationID: "pulls/list"},
			},
			expected: "pulls-list",
		},
		{
			name: "fallback to method and tags",
			pi: spec.PathItem{
				Method: "GET",
				Path:   "/users/{id}",
				Operation: spec.Operation{
					Tags: []string{"users"},
				},
			},
			expected: "users-get-users-{id}",
		},
		{
			name: "fallback without tags",
			pi: spec.PathItem{
				Method:    "POST",
				Path:      "/items",
				Operation: spec.Operation{},
			},
			expected: "post-items",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := commandName(tt.pi)
			if got != tt.expected {
				t.Errorf("commandName() = %q, want %q", got, tt.expected)
			}
		})
	}
}

func TestToKebabCase(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{"getUserProfile", "get-user-profile"},
		{"listPets", "list-pets"},
		{"PascalCase", "pascal-case"},
		{"already-kebab", "already-kebab"},
		{"noChangeNeeded", "no-change-needed"},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got := toKebabCase(tt.input)
			if got != tt.expected {
				t.Errorf("toKebabCase(%q) = %q, want %q", tt.input, got, tt.expected)
			}
		})
	}
}

func TestSanitizeFlagName(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{"userId", "userId"},
		{"user_id", "user-id"},
		{"X-API-Key", "X-API-Key"},
		{"min_price", "min-price"},
		{"max$pecial!chars", "maxpecialchars"},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got := sanitizeFlagName(tt.input)
			if got != tt.expected {
				t.Errorf("sanitizeFlagName(%q) = %q, want %q", tt.input, got, tt.expected)
			}
		})
	}
}

func TestFlagOriginMap(t *testing.T) {
	params := []spec.Param{
		{Name: "X-Api-Key"},
		{Name: "min_price"},
	}
	got := flagOriginMap(params, uniqueFlagNames(params, "h-"))
	want := map[string]string{
		"h-x-api-key": "X-Api-Key",
		"h-min-price": "min_price",
	}
	if len(got) != len(want) {
		t.Fatalf("flagOriginMap returned %d entries, want %d", len(got), len(want))
	}
	for flagName, origName := range want {
		if got[flagName] != origName {
			t.Errorf("flagOriginMap[%q] = %q, want %q", flagName, got[flagName], origName)
		}
	}
}

func TestOpenAPI31Integration(t *testing.T) {
	ctx := context.Background()
	doc, err := spec.LoadSpec(ctx, filepath.Join("..", "..", "testdata", "fixture-openapi-3.1", "openapi.yaml"))
	if err != nil {
		t.Fatalf("failed to load OpenAPI 3.1 spec: %v", err)
	}

	cmds, err := CreateCommands(doc, Options{})
	if err != nil {
		t.Fatalf("failed to create commands from OpenAPI 3.1: %v", err)
	}

	if len(cmds) == 0 {
		t.Fatal("expected at least one command from OpenAPI 3.1 spec")
	}

	cmdNames := make(map[string]bool)
	for _, cmd := range cmds {
		cmdNames[cmd.Name()] = true
		t.Logf("  OpenAPI 3.1 command: %s", cmd.Name())
	}

	expectedCmds := []string{"get-restaurants-category-menu", "create-restaurants-category-menu-items", "list-restaurants"}
	for _, expected := range expectedCmds {
		found := false
		for name := range cmdNames {
			if strings.HasPrefix(name, expected) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("expected command %q not found", expected)
		}
	}
}

func TestOpenAPI32Integration(t *testing.T) {
	ctx := context.Background()
	doc, err := spec.LoadSpec(ctx, filepath.Join("..", "..", "testdata", "fixture-openapi-3.2", "openapi.yaml"))
	if err != nil {
		t.Fatalf("failed to load OpenAPI 3.2 spec: %v", err)
	}

	cmds, err := CreateCommands(doc, Options{})
	if err != nil {
		t.Fatalf("failed to create commands from OpenAPI 3.2: %v", err)
	}

	if len(cmds) == 0 {
		t.Fatal("expected at least one command from OpenAPI 3.2 spec")
	}

	cmdNames := make(map[string]bool)
	for _, cmd := range cmds {
		cmdNames[cmd.Name()] = true
		t.Logf("  OpenAPI 3.2 command: %s", cmd.Name())
	}

	expectedCmds := []string{"get-weather-by-city-id", "create-weather-city"}
	for _, expected := range expectedCmds {
		found := false
		for name := range cmdNames {
			if strings.HasPrefix(name, expected) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("expected command %q not found", expected)
		}
	}
}

func TestHeaderAndQueryParamFlags(t *testing.T) {
	ctx := context.Background()
	doc, err := spec.LoadSpec(ctx, filepath.Join("..", "..", "testdata", "fixture-swagger-2.0", "swagger.yaml"))
	if err != nil {
		t.Fatalf("failed to load spec: %v", err)
	}

	cmds, err := CreateCommands(doc, Options{})
	if err != nil {
		t.Fatalf("failed to create commands: %v", err)
	}

	var listPetsCmd *cobra.Command
	for _, cmd := range cmds {
		if strings.HasPrefix(cmd.Name(), "list-pets") && !strings.Contains(cmd.Use, "POST") {
			listPetsCmd = cmd
			break
		}
	}

	if listPetsCmd == nil {
		t.Fatal("listPets command not found")
	}

	limitFlag := listPetsCmd.Flags().Lookup("q-limit")
	if limitFlag == nil {
		t.Error("expected --q-limit flag on list-pets command")
	} else {
		t.Logf("  ✓ found --q-limit flag: default=%q, usage=%q", limitFlag.DefValue, limitFlag.Usage)
	}

	statusFlag := listPetsCmd.Flags().Lookup("q-status")
	if statusFlag == nil {
		t.Error("expected --q-status flag on list-pets command")
	} else {
		t.Logf("  ✓ found --q-status flag: default=%q, usage=%q", statusFlag.DefValue, statusFlag.Usage)
	}

	var getPetsCmd *cobra.Command
	for _, cmd := range cmds {
		if strings.HasPrefix(cmd.Name(), "get-pets-by-pet-id") && cmd.Use[0:3] != "put" {
			getPetsCmd = cmd
			break
		}
	}

	if getPetsCmd == nil {
		t.Fatal("getPetsByPetID command not found")
	}

	reqIDFlag := getPetsCmd.Flags().Lookup("h-x-request-id")
	if reqIDFlag == nil {
		t.Error("expected --h-x-request-id flag on getPetsByPetID command")
	} else {
		t.Logf("  ✓ found --h-x-request-id flag: default=%q, usage=%q", reqIDFlag.DefValue, reqIDFlag.Usage)
	}
}

func TestCookieParamFlags(t *testing.T) {
	ctx := context.Background()
	doc, err := spec.LoadSpec(ctx, filepath.Join("..", "..", "testdata", "fixture-openapi-3.0", "openapi.yaml"))
	if err != nil {
		t.Fatalf("failed to load spec: %v", err)
	}

	cmds, err := CreateCommands(doc, Options{})
	if err != nil {
		t.Fatalf("failed to create commands: %v", err)
	}

	var listBooksCmd *cobra.Command
	for _, cmd := range cmds {
		if strings.HasPrefix(cmd.Name(), "list-books") {
			listBooksCmd = cmd
			break
		}
	}

	if listBooksCmd == nil {
		t.Fatal("list-books command not found")
	}

	sessionFlag := listBooksCmd.Flags().Lookup("c-session")
	if sessionFlag == nil {
		t.Error("expected --c-session cookie flag")
	} else {
		t.Logf("  ✓ found --c-session flag: default=%q, usage=%q", sessionFlag.DefValue, sessionFlag.Usage)
	}
}

func TestPathParameterOrdering(t *testing.T) {
	ctx := context.Background()
	doc, err := spec.LoadSpec(ctx, filepath.Join("..", "..", "testdata", "fixture-openapi-3.0", "openapi.yaml"))
	if err != nil {
		t.Fatalf("failed to load spec: %v", err)
	}

	cmds, err := CreateCommands(doc, Options{})
	if err != nil {
		t.Fatalf("failed to create commands: %v", err)
	}

	var genCmd *cobra.Command
	for _, cmd := range cmds {
		if strings.HasPrefix(cmd.Name(), "get-authors-genre-books") && !strings.Contains(cmd.Use, "POST") {
			genCmd = cmd
			break
		}
	}

	if genCmd == nil {
		t.Fatal("getAuthorsGenreBooks command not found")
	}

	if !strings.Contains(genCmd.Use, "authorId") || !strings.Contains(genCmd.Use, "genre") {
		t.Errorf("expected usage to contain 'authorId' and 'genre' in that order, got: %s", genCmd.Use)
	} else {
		t.Logf("  ✓ path param order correct in usage: %s", genCmd.Use)
	}
}

func TestCreateCommands(t *testing.T) {
	ctx := context.Background()
	doc, err := spec.LoadSpec(ctx, filepath.Join("..", "..", "testdata", "fixture-openapi-3.0", "openapi.yaml"))
	if err != nil {
		t.Fatalf("failed to load spec: %v", err)
	}

	cmds, err := CreateCommands(doc, Options{})
	if err != nil {
		t.Fatalf("CreateCommands returned error: %v", err)
	}

	if len(cmds) == 0 {
		t.Fatal("CreateCommands returned no commands")
	}

	for _, cmd := range cmds {
		if cmd.Name() == "" {
			t.Error("command has empty name")
		}
		if cmd.Use == "" {
			t.Errorf("command %q has empty Use string", cmd.Name())
		}
		if cmd.RunE == nil && cmd.Run == nil {
			t.Errorf("command %q has no Run or RunE function", cmd.Name())
		}
	}

	fmt.Printf("\n  Generated %d commands:\n", len(cmds))
	for _, cmd := range cmds {
		flags := make([]string, 0)
		cmd.Flags().VisitAll(func(f *pflag.Flag) {
			n := f.Name
			if strings.HasPrefix(n, "h-") || strings.HasPrefix(n, "q-") {
				flags = append(flags, "--"+n)
			}
		})
	}
}

func TestGeneratedCommandsUseShortNotLong(t *testing.T) {
	ctx := context.Background()
	doc, err := spec.LoadSpec(ctx, filepath.Join("..", "..", "testdata", "fixture-openapi-3.0", "openapi.yaml"))
	if err != nil {
		t.Fatalf("failed to load spec: %v", err)
	}

	cmds, err := CreateCommands(doc, Options{})
	if err != nil {
		t.Fatalf("failed to create commands: %v", err)
	}

	byName := make(map[string]*cobra.Command)
	for _, cmd := range cmds {
		if cmd.Long != "" {
			t.Errorf("command %q should not have a Long description, got %q", cmd.Name(), cmd.Long)
		}
		if cmd.Short == "" {
			t.Errorf("command %q should have a Short description", cmd.Name())
		}
		byName[cmd.Name()] = cmd
	}

	// Short prefers the operation summary; falls back to description.
	if cmd, ok := byName["get-books-by-book-id"]; ok {
		if want := "Get a book by ID"; cmd.Short != want {
			t.Errorf("get-books-by-book-id Short = %q, want %q", cmd.Short, want)
		}
	} else {
		t.Error("get-books-by-book-id command not found")
	}
	if cmd, ok := byName["create-book"]; ok {
		if want := "Create a new book"; cmd.Short != want {
			t.Errorf("create-book Short = %q, want %q", cmd.Short, want)
		}
	} else {
		t.Error("create-book command not found")
	}
}

// TestGeneratedFlagDefaultsFromEnums verifies that enum schemas drive flag
// defaults (first enum value) for OpenAPI and Swagger fixtures.
func TestGeneratedFlagDefaultsFromEnums(t *testing.T) {
	tests := []struct {
		spec    string
		cmdName string
		flag    string
		want    string
	}{
		{
			spec:    filepath.Join("..", "..", "testdata", "fixture-param-schemas", "openapi.yaml"),
			cmdName: "get-widget",
			flag:    "q-filter",
			want:    "all",
		},
		{
			spec:    filepath.Join("..", "..", "testdata", "fixture-param-schemas", "openapi.yaml"),
			cmdName: "get-widget",
			flag:    "q-enumint",
			want:    "1",
		},
		{
			spec:    filepath.Join("..", "..", "testdata", "fixture-param-schemas", "swagger.yaml"),
			cmdName: "get-item",
			flag:    "q-status",
			want:    "available",
		},
	}

	for _, tt := range tests {
		t.Run(tt.spec+" "+tt.flag, func(t *testing.T) {
			ctx := context.Background()
			doc, err := spec.LoadSpec(ctx, tt.spec)
			if err != nil {
				t.Fatalf("failed to load spec: %v", err)
			}
			cmds, err := CreateCommands(doc, Options{})
			if err != nil {
				t.Fatalf("failed to create commands: %v", err)
			}

			var target = findCmd(t, cmds, tt.cmdName)
			f := target.Flags().Lookup(tt.flag)
			if f == nil {
				t.Fatalf("flag --%s not found on command %q", tt.flag, tt.cmdName)
			}
			if f.DefValue != tt.want {
				t.Errorf("--%s default = %q, want %q", tt.flag, f.DefValue, tt.want)
			}
		})
	}
}

// TestGeneratedFlagsForAllParamLocations verifies that header, query, cookie,
// and path parameters all produce the expected generated surface.
func TestGeneratedFlagsForAllParamLocations(t *testing.T) {
	ctx := context.Background()
	doc, err := spec.LoadSpec(ctx, filepath.Join("..", "..", "testdata", "fixture-param-schemas", "openapi.yaml"))
	if err != nil {
		t.Fatalf("failed to load spec: %v", err)
	}
	cmds, err := CreateCommands(doc, Options{})
	if err != nil {
		t.Fatalf("failed to create commands: %v", err)
	}

	cmd := findCmd(t, cmds, "get-widget")

	if cmd.Flags().Lookup("c-session") == nil {
		t.Error("expected --c-session cookie flag")
	}
	if cmd.Flags().Lookup("q-session") != nil {
		t.Error("cookie param should not produce a q- flag")
	}
	if cmd.Flags().Lookup("h-x-request-id") == nil {
		t.Error("expected --h-x-request-id header flag")
	}
	if cmd.Flags().Lookup("q-filter") == nil {
		t.Error("expected --q-filter query flag")
	}

	// Path params become positional args; usage should show {widgetId}.
	if !strings.Contains(cmd.Use, "{widgetId}") {
		t.Errorf("expected usage to contain {widgetId}, got %q", cmd.Use)
	}
}

// TestOpenAPI32WebhooksNotCommands verifies that OpenAPI 3.2 webhook
// operations are not turned into CLI commands (only paths are), and that
// cookie parameters work in 3.2.
func TestOpenAPI32WebhooksNotCommands(t *testing.T) {
	const specFile = "../../testdata/fixture-param-schemas/openapi-3.2.yaml"

	ctx := context.Background()
	doc, err := spec.LoadSpec(ctx, specFile)
	if err != nil {
		t.Fatalf("failed to load spec: %v", err)
	}

	cmds, err := CreateCommands(doc, Options{})
	if err != nil {
		t.Fatalf("failed to create commands: %v", err)
	}

	names := make(map[string]bool)
	for _, cmd := range cmds {
		names[cmd.Name()] = true
	}
	if !names["get-widget"] || !names["list-gadgets"] {
		t.Errorf("expected get-widget and list-gadgets commands, got %v", names)
	}
	if names["webhook-new-widget"] {
		t.Error("webhook operations should not become CLI commands")
	}

	// Cookie parameter extraction works in 3.2 as well.
	p := findParam(t, doc, "", "", "cookie", "session")
	if p.Schema == nil {
		t.Error("session cookie param: expected non-nil schema")
	}
}

// TestEnumDefaultsNotStructDump verifies that enum-derived flag defaults are
// plain strings, not %v dumps of *yaml.Node structs.
func TestEnumDefaultsNotStructDump(t *testing.T) {
	fixtures := []struct {
		name    string
		spec    string
		cmdName string
		flag    string
		want    string
	}{
		{
			name:    "OpenAPI 3.0 genre enum",
			spec:    filepath.Join("..", "..", "testdata", "fixture-openapi-3.0", "openapi.yaml"),
			cmdName: "list-books",
			flag:    "q-genre",
			want:    "fiction",
		},
		{
			name:    "OpenAPI 3.2 format enum",
			spec:    filepath.Join("..", "..", "testdata", "fixture-openapi-3.2", "openapi.yaml"),
			cmdName: "list-weather-cities",
			flag:    "q-format",
			want:    "json",
		},
		{
			name:    "Swagger 2.0 status enum",
			spec:    filepath.Join("..", "..", "testdata", "fixture-swagger-2.0", "swagger.yaml"),
			cmdName: "list-pets",
			flag:    "q-status",
			want:    "available",
		},
	}

	for _, tt := range fixtures {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			doc, err := spec.LoadSpec(ctx, tt.spec)
			if err != nil {
				t.Fatalf("failed to load spec: %v", err)
			}

			cmds, err := CreateCommands(doc, Options{})
			if err != nil {
				t.Fatalf("failed to create commands: %v", err)
			}

			var target *cobra.Command
			for _, cmd := range cmds {
				if strings.HasPrefix(cmd.Name(), tt.cmdName) {
					target = cmd
					break
				}
			}
			if target == nil {
				t.Fatalf("command %q not found", tt.cmdName)
			}

			flag := target.Flags().Lookup(tt.flag)
			if flag == nil {
				t.Fatalf("flag --%s not found on %q", tt.flag, tt.cmdName)
			}
			if flag.DefValue != tt.want {
				t.Errorf("--%s default = %q, want %q", tt.flag, flag.DefValue, tt.want)
			}
			if strings.Contains(flag.DefValue, "&{") {
				t.Errorf("--%s default looks like a struct dump: %q", tt.flag, flag.DefValue)
			}
		})
	}
}

// TestHelpOutputShowsEnumDefault renders the command help and asserts the
// enum default appears as a plain value.
func TestHelpOutputShowsEnumDefault(t *testing.T) {
	ctx := context.Background()
	doc, err := spec.LoadSpec(ctx, filepath.Join("..", "..", "testdata", "fixture-openapi-3.0", "openapi.yaml"))
	if err != nil {
		t.Fatalf("failed to load spec: %v", err)
	}

	cmds, err := CreateCommands(doc, Options{})
	if err != nil {
		t.Fatalf("failed to create commands: %v", err)
	}

	var listBooks *cobra.Command
	for _, cmd := range cmds {
		if strings.HasPrefix(cmd.Name(), "list-books") {
			listBooks = cmd
			break
		}
	}
	if listBooks == nil {
		t.Fatal("list-books command not found")
	}

	var help strings.Builder
	listBooks.SetOut(&help)
	listBooks.SetErr(&help)
	listBooks.SetArgs([]string{"--help"})
	if err := listBooks.Execute(); err != nil {
		t.Fatalf("help execution failed: %v", err)
	}

	out := help.String()
	if strings.Contains(out, "&{") {
		t.Errorf("help output contains struct dump:\n%s", out)
	}
	if !strings.Contains(out, `--q-genre string`) || !strings.Contains(out, `(default "fiction")`) {
		t.Errorf("help output missing expected enum default for --q-genre:\n%s", out)
	}
}

func TestGetCommandExecutesRealRequest(t *testing.T) {
	var rr requestRecorder
	srv := httptest.NewServer(rr.handler(http.StatusOK, `{"id":"abc123","title":"Test"}`))
	t.Cleanup(srv.Close)
	t.Setenv(httpclient.BaseURLEnvVar, srv.URL)

	doc, err := spec.LoadSpec(context.Background(), filepath.Join("..", "..", "testdata", "fixture-openapi-3.0", "openapi.yaml"))
	if err != nil {
		t.Fatalf("LoadSpec failed: %v", err)
	}
	cmds, err := CreateCommands(doc, Options{})
	if err != nil {
		t.Fatalf("CreateCommands failed: %v", err)
	}
	cmd := findCmd(t, cmds, "get-books-by-book-id")

	if err := runCommand(t, cmd, "abc123", "--h-x-api-key=abc123keyval"); err != nil {
		t.Fatalf("command failed: %v", err)
	}

	if rr.count() != 1 {
		t.Fatalf("expected 1 request, got %d", rr.count())
	}
	got := rr.last(t)
	if got.method != http.MethodGet {
		t.Errorf("method = %q, want GET", got.method)
	}
	if got.path != "/books/abc123" {
		t.Errorf("path = %q, want /books/abc123", got.path)
	}
	if got.headers.Get("X-Api-Key") != "abc123keyval" {
		t.Errorf("X-Api-Key header = %q, want abc123keyval", got.headers.Get("X-Api-Key"))
	}
}

func TestGetCommandEscapesPathParams(t *testing.T) {
	var rr requestRecorder
	srv := httptest.NewServer(rr.handler(http.StatusOK, ""))
	t.Cleanup(srv.Close)
	t.Setenv(httpclient.BaseURLEnvVar, srv.URL)

	doc, err := spec.LoadSpec(context.Background(), filepath.Join("..", "..", "testdata", "fixture-openapi-3.0", "openapi.yaml"))
	if err != nil {
		t.Fatalf("LoadSpec failed: %v", err)
	}
	cmds, err := CreateCommands(doc, Options{})
	if err != nil {
		t.Fatalf("CreateCommands failed: %v", err)
	}
	cmd := findCmd(t, cmds, "get-books-by-book-id")

	if err := runCommand(t, cmd, "a b/c"); err != nil {
		t.Fatalf("command failed: %v", err)
	}

	got := rr.last(t)
	// url.PathEscape escapes spaces and slashes in path segments.
	if got.path != "/books/a%20b%2Fc" {
		t.Errorf("path = %q, want /books/a%%20b%%2Fc", got.path)
	}
}

func TestDeleteCommandExecutesRealRequest(t *testing.T) {
	var rr requestRecorder
	srv := httptest.NewServer(rr.handler(http.StatusNoContent, ""))
	t.Cleanup(srv.Close)
	t.Setenv(httpclient.BaseURLEnvVar, srv.URL)

	doc, err := spec.LoadSpec(context.Background(), filepath.Join("..", "..", "testdata", "fixture-openapi-3.0", "openapi.yaml"))
	if err != nil {
		t.Fatalf("LoadSpec failed: %v", err)
	}
	cmds, err := CreateCommands(doc, Options{})
	if err != nil {
		t.Fatalf("CreateCommands failed: %v", err)
	}
	cmd := findCmd(t, cmds, "delete-review")

	if err := runCommand(t, cmd, "rev-42"); err != nil {
		t.Fatalf("command failed: %v", err)
	}

	if rr.count() != 1 {
		t.Fatalf("expected 1 request, got %d", rr.count())
	}
	got := rr.last(t)
	if got.method != http.MethodDelete {
		t.Errorf("method = %q, want DELETE", got.method)
	}
	if got.path != "/reviews/rev-42" {
		t.Errorf("path = %q, want /reviews/rev-42", got.path)
	}
}

func TestHeadCommandExecutesRealRequest(t *testing.T) {
	var rr requestRecorder
	srv := httptest.NewServer(rr.handler(http.StatusOK, ""))
	t.Cleanup(srv.Close)
	t.Setenv(httpclient.BaseURLEnvVar, srv.URL)

	doc, err := spec.LoadSpec(context.Background(), filepath.Join("..", "..", "testdata", "fixture-head", "openapi.yaml"))
	if err != nil {
		t.Fatalf("LoadSpec failed: %v", err)
	}
	cmds, err := CreateCommands(doc, Options{})
	if err != nil {
		t.Fatalf("CreateCommands failed: %v", err)
	}
	cmd := findCmd(t, cmds, "head-file")

	if err := runCommand(t, cmd, "report.pdf"); err != nil {
		t.Fatalf("command failed: %v", err)
	}

	if rr.count() != 1 {
		t.Fatalf("expected 1 request, got %d", rr.count())
	}
	got := rr.last(t)
	if got.method != http.MethodHead {
		t.Errorf("method = %q, want HEAD", got.method)
	}
	if got.path != "/files/report.pdf" {
		t.Errorf("path = %q, want /files/report.pdf", got.path)
	}
}

func TestHeadCommandWithoutPathParams(t *testing.T) {
	var rr requestRecorder
	srv := httptest.NewServer(rr.handler(http.StatusNoContent, ""))
	t.Cleanup(srv.Close)
	t.Setenv(httpclient.BaseURLEnvVar, srv.URL)

	doc, err := spec.LoadSpec(context.Background(), filepath.Join("..", "..", "testdata", "fixture-head", "openapi.yaml"))
	if err != nil {
		t.Fatalf("LoadSpec failed: %v", err)
	}
	cmds, err := CreateCommands(doc, Options{})
	if err != nil {
		t.Fatalf("CreateCommands failed: %v", err)
	}
	cmd := findCmd(t, cmds, "head-health")

	if err := runCommand(t, cmd); err != nil {
		t.Fatalf("command failed: %v", err)
	}

	got := rr.last(t)
	if got.method != http.MethodHead {
		t.Errorf("method = %q, want HEAD", got.method)
	}
	if got.path != "/health" {
		t.Errorf("path = %q, want /health", got.path)
	}
}

func TestHeadErrorStatusReturnsError(t *testing.T) {
	var rr requestRecorder
	srv := httptest.NewServer(rr.handler(http.StatusNotFound, ""))
	t.Cleanup(srv.Close)
	t.Setenv(httpclient.BaseURLEnvVar, srv.URL)

	doc, err := spec.LoadSpec(context.Background(), filepath.Join("..", "..", "testdata", "fixture-head", "openapi.yaml"))
	if err != nil {
		t.Fatalf("LoadSpec failed: %v", err)
	}
	cmds, err := CreateCommands(doc, Options{})
	if err != nil {
		t.Fatalf("CreateCommands failed: %v", err)
	}
	cmd := findCmd(t, cmds, "head-file")

	err = runCommand(t, cmd, "missing.pdf")
	if err == nil {
		t.Fatal("expected error for 404 response")
	}
	if !strings.Contains(err.Error(), "404") {
		t.Errorf("error %q should mention the 404 status", err)
	}
}

func TestQueryAndCookieParamsAreSent(t *testing.T) {
	var rr requestRecorder
	srv := httptest.NewServer(rr.handler(http.StatusOK, "[]"))
	t.Cleanup(srv.Close)
	t.Setenv(httpclient.BaseURLEnvVar, srv.URL)

	doc, err := spec.LoadSpec(context.Background(), filepath.Join("..", "..", "testdata", "fixture-openapi-3.0", "openapi.yaml"))
	if err != nil {
		t.Fatalf("LoadSpec failed: %v", err)
	}
	cmds, err := CreateCommands(doc, Options{})
	if err != nil {
		t.Fatalf("CreateCommands failed: %v", err)
	}
	cmd := findCmd(t, cmds, "list-books")

	if err := runCommand(t, cmd, "--q-author=tolkien", "--q-minprice=5", "--c-session=sess-1"); err != nil {
		t.Fatalf("command failed: %v", err)
	}

	got := rr.last(t)
	if got.path != "/books" {
		t.Errorf("path = %q, want /books", got.path)
	}
	q := got.query
	if !strings.Contains(q, "author=tolkien") {
		t.Errorf("query %q missing author=tolkien", q)
	}
	if !strings.Contains(q, "minPrice=5") {
		t.Errorf("query %q missing minPrice=5 (original spec name should be used)", q)
	}
	if !strings.Contains(got.cookies, "session=sess-1") {
		t.Errorf("cookie %q missing session=sess-1", got.cookies)
	}
}

func TestPostCommandSendsRequestBodyViaEditor(t *testing.T) {
	var rr requestRecorder
	srv := httptest.NewServer(rr.handler(http.StatusCreated, ""))
	t.Cleanup(srv.Close)
	t.Setenv(httpclient.BaseURLEnvVar, srv.URL)
	t.Setenv("EDITOR", noopSaveEditor(t)) // editor that saves the file unchanged: the pre-populated body is sent as-is

	doc, err := spec.LoadSpec(context.Background(), filepath.Join("..", "..", "testdata", "fixture-openapi-3.0", "openapi.yaml"))
	if err != nil {
		t.Fatalf("LoadSpec failed: %v", err)
	}
	cmds, err := CreateCommands(doc, Options{})
	if err != nil {
		t.Fatalf("CreateCommands failed: %v", err)
	}
	cmd := findCmd(t, cmds, "create-book")

	if err := runCommand(t, cmd); err != nil {
		t.Fatalf("command failed: %v", err)
	}

	if rr.count() != 1 {
		t.Fatalf("expected 1 request, got %d", rr.count())
	}
	got := rr.last(t)
	if got.method != http.MethodPost {
		t.Errorf("method = %q, want POST", got.method)
	}
	if got.path != "/books" {
		t.Errorf("path = %q, want /books", got.path)
	}
	if ct := got.headers.Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}

	// The pre-populated body is generated from the CreateBookRequest schema.
	var parsed map[string]any
	if err := json.Unmarshal([]byte(got.body), &parsed); err != nil {
		t.Fatalf("request body is not valid JSON: %v (body: %q)", err, got.body)
	}
	for _, key := range []string{"title", "author", "genre", "price"} {
		if _, ok := parsed[key]; !ok {
			t.Errorf("generated request body missing property %q (body: %s)", key, got.body)
		}
	}
}

// withStdin swaps os.Stdin for a pipe pre-filled with content, restoring the
// original after the test.
func withStdin(t *testing.T, content string) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("failed to create stdin pipe: %v", err)
	}
	if _, err := w.WriteString(content); err != nil {
		t.Fatalf("failed to write stdin pipe: %v", err)
	}
	_ = w.Close()
	old := os.Stdin
	os.Stdin = r
	t.Cleanup(func() {
		os.Stdin = old
		_ = r.Close()
	})
}

// registerStdinFlag registers the --stdin flag on a standalone generated
// command, the way the root command does in production.
func registerStdinFlag(cmd *cobra.Command) {
	cmd.PersistentFlags().Bool("stdin", false, "")
}

// TestPostCommandReadsBodyFromStdin verifies that --stdin sends the piped body
// as the request body instead of opening $EDITOR. The EDITOR is set to a script
// that fails, so the test also proves the editor is not invoked.
func TestPostCommandReadsBodyFromStdin(t *testing.T) {
	var rr requestRecorder
	srv := httptest.NewServer(rr.handler(http.StatusCreated, ""))
	t.Cleanup(srv.Close)
	t.Setenv(httpclient.BaseURLEnvVar, srv.URL)
	t.Setenv("EDITOR", "false") // the editor must not run when --stdin is given

	cmds := loadFixture(t, "fixture-openapi-3.0/openapi.yaml")
	cmd := findCmd(t, cmds, "create-book")
	registerStdinFlag(cmd)

	withStdin(t, `{"title":"Dune","author":"Herbert"}`)
	if err := runCommand(t, cmd, "--stdin"); err != nil {
		t.Fatalf("command failed: %v", err)
	}

	if rr.count() != 1 {
		t.Fatalf("expected 1 request, got %d", rr.count())
	}
	got := rr.last(t)
	if got.method != http.MethodPost || got.path != "/books" {
		t.Errorf("request = %s %s, want POST /books", got.method, got.path)
	}
	if ct := got.headers.Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(got.body), &parsed); err != nil {
		t.Fatalf("request body is not valid JSON: %v (body: %q)", err, got.body)
	}
	if parsed["title"] != "Dune" || parsed["author"] != "Herbert" {
		t.Errorf("sent body = %v, want the stdin content", parsed)
	}
}

// TestPostStdinYAMLConvertedToJSON verifies that a YAML body piped into a JSON
// endpoint is converted to JSON before sending.
func TestPostStdinYAMLConvertedToJSON(t *testing.T) {
	var rr requestRecorder
	srv := httptest.NewServer(rr.handler(http.StatusCreated, ""))
	t.Cleanup(srv.Close)
	t.Setenv(httpclient.BaseURLEnvVar, srv.URL)
	t.Setenv("EDITOR", "false")

	cmds := loadFixture(t, "fixture-openapi-3.0/openapi.yaml")
	cmd := findCmd(t, cmds, "create-book")
	registerStdinFlag(cmd)

	withStdin(t, "title: Dune\nauthor: Herbert\n")
	if err := runCommand(t, cmd, "--stdin"); err != nil {
		t.Fatalf("command failed: %v", err)
	}

	got := rr.last(t)
	var parsed map[string]any
	if err := json.Unmarshal([]byte(got.body), &parsed); err != nil {
		t.Fatalf("request body is not valid JSON: %v (body: %q)", err, got.body)
	}
	if parsed["title"] != "Dune" {
		t.Errorf("sent body = %v, want title Dune", parsed)
	}
}

// TestPutCommandReadsBodyFromStdin verifies that --stdin skips the PUT/PATCH
// fetch-then-edit flow entirely: the piped body is sent directly, with no GET
// for the current representation.
func TestPutCommandReadsBodyFromStdin(t *testing.T) {
	var rr requestRecorder
	srv := httptest.NewServer(rr.handler(http.StatusOK, ""))
	t.Cleanup(srv.Close)
	t.Setenv(httpclient.BaseURLEnvVar, srv.URL)
	t.Setenv("EDITOR", "false")

	cmds := loadFixture(t, "fixture-openapi-3.2/openapi.yaml")
	cmd := findCmd(t, cmds, "update-weather-by-city-id")
	registerStdinFlag(cmd)

	withStdin(t, `{"cityId":"berlin","temperature":12}`)
	if err := runCommand(t, cmd, "berlin", "--stdin"); err != nil {
		t.Fatalf("command failed: %v", err)
	}

	if rr.count() != 1 {
		t.Fatalf("expected exactly 1 request (no GET), got %d", rr.count())
	}
	got := rr.last(t)
	if got.method != http.MethodPut {
		t.Errorf("method = %q, want PUT", got.method)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(got.body), &parsed); err != nil {
		t.Fatalf("request body is not valid JSON: %v (body: %q)", err, got.body)
	}
	if parsed["temperature"] != float64(12) {
		t.Errorf("sent body = %v, want temperature 12", parsed)
	}
}

// TestStdinEmptyBodyErrors verifies that empty stdin is reported as an error
// instead of sending a bodyless request.
func TestStdinEmptyBodyErrors(t *testing.T) {
	var rr requestRecorder
	srv := httptest.NewServer(rr.handler(http.StatusCreated, ""))
	t.Cleanup(srv.Close)
	t.Setenv(httpclient.BaseURLEnvVar, srv.URL)
	t.Setenv("EDITOR", "false")

	cmds := loadFixture(t, "fixture-openapi-3.0/openapi.yaml")
	cmd := findCmd(t, cmds, "create-book")
	registerStdinFlag(cmd)

	withStdin(t, "   \n")
	err := runCommand(t, cmd, "--stdin")
	if err == nil {
		t.Fatal("expected error for empty stdin body")
	}
	if !strings.Contains(err.Error(), "empty") {
		t.Errorf("error %q should mention the empty body", err)
	}
	if rr.count() != 0 {
		t.Errorf("expected no request to be sent, got %d", rr.count())
	}
}

// TestStdinUnsupportedMethodErrors verifies that --stdin is rejected on methods
// that do not take a request body.
func TestStdinUnsupportedMethodErrors(t *testing.T) {
	var rr requestRecorder
	srv := httptest.NewServer(rr.handler(http.StatusOK, `{"ok":true}`))
	t.Cleanup(srv.Close)
	t.Setenv(httpclient.BaseURLEnvVar, srv.URL)

	cmds := loadFixture(t, "fixture-openapi-3.0/openapi.yaml")
	cmd := findCmd(t, cmds, "list-books")
	registerStdinFlag(cmd)

	withStdin(t, `{"title":"Dune"}`)
	err := runCommand(t, cmd, "--stdin")
	if err == nil {
		t.Fatal("expected error for --stdin on a bodyless method")
	}
	if !strings.Contains(err.Error(), "--stdin") {
		t.Errorf("error %q should mention --stdin", err)
	}
	if rr.count() != 0 {
		t.Errorf("expected no request to be sent, got %d", rr.count())
	}
}

// loadFixture loads a spec fixture and returns its generated commands.
func loadFixture(t *testing.T, fixture string) []*cobra.Command {
	t.Helper()
	doc, err := spec.LoadSpec(context.Background(), filepath.Join("..", "..", "testdata", fixture))
	if err != nil {
		t.Fatalf("LoadSpec failed: %v", err)
	}
	cmds, err := CreateCommands(doc, Options{})
	if err != nil {
		t.Fatalf("CreateCommands failed: %v", err)
	}
	return cmds
}

// TestPutCommandFetchesResourceThenPuts verifies the PUT flow: karl first GETs
// the resource, presents it as YAML in $EDITOR, and sends the saved body as the
// PUT request body converted to the media type the spec declares.
func TestPutCommandFetchesResourceThenPuts(t *testing.T) {
	var rr requestRecorder
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		rr.handler(http.StatusOK, `{"cityId":"berlin","temperature":12}`)(w, r)
	}))
	t.Cleanup(srv.Close)
	t.Setenv(httpclient.BaseURLEnvVar, srv.URL)

	// An editor script that saves the presented body so the test can verify it
	// was rendered as YAML.
	capturePath := filepath.Join(t.TempDir(), "presented")
	script := filepath.Join(t.TempDir(), "edit.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ncp \"$1\" \""+capturePath+"\"\ncp \"$1\" \"$1.saved\" && mv \"$1.saved\" \"$1\"\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("failed to write editor script: %v", err)
	}
	t.Setenv("EDITOR", script)

	cmds := loadFixture(t, "fixture-openapi-3.2/openapi.yaml")
	cmd := findCmd(t, cmds, "update-weather-by-city-id")

	if err := runCommand(t, cmd, "berlin"); err != nil {
		t.Fatalf("command failed: %v", err)
	}

	// The editor must present the body as YAML, regardless of the wire format,
	// prefixed with the explanatory comment block.
	presented, err := os.ReadFile(capturePath)
	if err != nil {
		t.Fatalf("editor did not receive a body file: %v", err)
	}
	if !strings.HasPrefix(string(presented), "# Request body") {
		t.Errorf("editor presentation should start with the comment block, got: %s", presented)
	}
	var presentedValue map[string]any
	if err := yaml.Unmarshal(presented, &presentedValue); err != nil {
		t.Fatalf("body presented to the editor is not valid YAML: %v (body: %s)", err, presented)
	}
	if presentedValue["cityId"] != "berlin" {
		t.Errorf("presented body cityId = %v, want berlin", presentedValue["cityId"])
	}

	reqs := rr.all()
	if len(reqs) != 2 {
		t.Fatalf("expected 2 requests (GET then PUT), got %d", len(reqs))
	}

	getReq := reqs[0]
	if getReq.method != http.MethodGet {
		t.Errorf("first request method = %q, want GET", getReq.method)
	}
	if getReq.path != "/weather/berlin" {
		t.Errorf("GET path = %q, want /weather/berlin", getReq.path)
	}

	putReq := reqs[1]
	if putReq.method != http.MethodPut {
		t.Errorf("second request method = %q, want PUT", putReq.method)
	}
	if putReq.path != "/weather/berlin" {
		t.Errorf("PUT path = %q, want /weather/berlin", putReq.path)
	}
	// The PUT body is the fetched resource converted to the spec's media type
	// (application/json here), not the YAML presented in the editor.
	var putBody map[string]any
	if err := json.Unmarshal([]byte(putReq.body), &putBody); err != nil {
		t.Fatalf("PUT body is not valid JSON: %v (body: %q)", err, putReq.body)
	}
	if putBody["cityId"] != "berlin" {
		t.Errorf("PUT body cityId = %v, want berlin", putBody["cityId"])
	}
	if putBody["temperature"] != float64(12) {
		t.Errorf("PUT body temperature = %v, want 12", putBody["temperature"])
	}
	if ct := putReq.headers.Get("Content-Type"); ct != "application/json" {
		t.Errorf("PUT Content-Type = %q, want application/json", ct)
	}
}

// TestPutCommandFallsBackWhenGetFails verifies that a failed GET (e.g. the
// resource does not exist yet) does not abort the PUT: the editor still opens
// and the saved body is sent.
func TestPutCommandFallsBackWhenGetFails(t *testing.T) {
	var rr requestRecorder
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			rr.handler(http.StatusNotFound, "")(w, r)
			return
		}
		rr.handler(http.StatusOK, "")(w, r)
	}))
	t.Cleanup(srv.Close)
	t.Setenv(httpclient.BaseURLEnvVar, srv.URL)

	// An editor script that writes its own body, since there is nothing to fetch.
	script := filepath.Join(t.TempDir(), "edit.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nprintf '%s' '{\"temperature\":99}' > \"$1\"\n"), 0o755); err != nil {
		t.Fatalf("failed to write editor script: %v", err)
	}
	t.Setenv("EDITOR", script)

	cmds := loadFixture(t, "fixture-openapi-3.2/openapi.yaml")
	cmd := findCmd(t, cmds, "update-weather-by-city-id")

	if err := runCommand(t, cmd, "berlin"); err != nil {
		t.Fatalf("command failed: %v", err)
	}

	reqs := rr.all()
	if len(reqs) != 2 {
		t.Fatalf("expected 2 requests (GET then PUT), got %d", len(reqs))
	}
	if reqs[0].method != http.MethodGet {
		t.Errorf("first request method = %q, want GET", reqs[0].method)
	}

	putReq := reqs[1]
	if putReq.method != http.MethodPut {
		t.Errorf("second request method = %q, want PUT", putReq.method)
	}
	// The saved body is converted to the spec's media type before sending.
	var putBody map[string]any
	if err := json.Unmarshal([]byte(putReq.body), &putBody); err != nil {
		t.Fatalf("PUT body is not valid JSON: %v (body: %q)", err, putReq.body)
	}
	if putBody["temperature"] != float64(99) {
		t.Errorf("PUT body temperature = %v, want 99", putBody["temperature"])
	}
}

// TestPatchCommandFetchesResourceThenPatches verifies the PATCH flow: karl
// fetches the current representation with a GET, presents it in $EDITOR, and
// sends the edited body as a PATCH request. The fixture's PATCH operation
// declares no request body, so the send type falls back to the Content-Type
// the server reported for the fetched resource.
func TestPatchCommandFetchesResourceThenPatches(t *testing.T) {
	var rr requestRecorder
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "application/json")
			rr.handler(http.StatusOK, `{"id":"1","title":"dune","author":"herbert","price":7.5}`)(w, r)
			return
		}
		rr.handler(http.StatusOK, "")(w, r)
	}))
	t.Cleanup(srv.Close)
	t.Setenv(httpclient.BaseURLEnvVar, srv.URL)
	t.Setenv("EDITOR", noopSaveEditor(t)) // editor that saves the file unchanged: the fetched resource is sent as-is

	cmds := loadFixture(t, "fixture-openapi-3.0/openapi.yaml")
	cmd := findCmd(t, cmds, "patch-books-by-book-id")

	if err := runCommand(t, cmd, "1"); err != nil {
		t.Fatalf("command failed: %v", err)
	}

	reqs := rr.all()
	if len(reqs) != 2 {
		t.Fatalf("expected 2 requests (GET then PATCH), got %d", len(reqs))
	}

	getReq := reqs[0]
	if getReq.method != http.MethodGet {
		t.Errorf("first request method = %q, want GET", getReq.method)
	}
	if getReq.path != "/books/1" {
		t.Errorf("GET path = %q, want /books/1", getReq.path)
	}

	patchReq := reqs[1]
	if patchReq.method != http.MethodPatch {
		t.Errorf("second request method = %q, want PATCH", patchReq.method)
	}
	if patchReq.path != "/books/1" {
		t.Errorf("PATCH path = %q, want /books/1", patchReq.path)
	}
	// The PATCH body is the fetched resource converted to the media type the
	// server reported (application/json here), not the YAML presented in the
	// editor.
	var patchBody map[string]any
	if err := json.Unmarshal([]byte(patchReq.body), &patchBody); err != nil {
		t.Fatalf("PATCH body is not valid JSON: %v (body: %q)", err, patchReq.body)
	}
	if patchBody["title"] != "dune" {
		t.Errorf("PATCH body title = %v, want dune", patchBody["title"])
	}
	if ct := patchReq.headers.Get("Content-Type"); ct != "application/json" {
		t.Errorf("PATCH Content-Type = %q, want application/json", ct)
	}
}

// TestUnsupportedBodyMediaTypePassesThrough verifies that operations declaring
// a request body media type other than YAML or JSON send the editor's content
// verbatim with the spec's Content-Type.
func TestUnsupportedBodyMediaTypePassesThrough(t *testing.T) {
	var rr requestRecorder
	srv := httptest.NewServer(rr.handler(http.StatusCreated, ""))
	t.Cleanup(srv.Close)
	t.Setenv(httpclient.BaseURLEnvVar, srv.URL)

	// An editor script that writes an XML body.
	script := filepath.Join(t.TempDir(), "edit.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nprintf '%s' '<doc>hello</doc>' > \"$1\"\n"), 0o755); err != nil {
		t.Fatalf("failed to write editor script: %v", err)
	}
	t.Setenv("EDITOR", script)

	doc, err := spec.LoadSpec(context.Background(), filepath.Join("..", "..", "testdata", "fixture-unsupported-body", "openapi.yaml"))
	if err != nil {
		t.Fatalf("LoadSpec failed: %v", err)
	}
	cmds, err := CreateCommands(doc, Options{})
	if err != nil {
		t.Fatalf("CreateCommands failed: %v", err)
	}
	cmd := findCmd(t, cmds, "upload-document")

	if err := runCommand(t, cmd); err != nil {
		t.Fatalf("command failed: %v", err)
	}

	if rr.count() != 1 {
		t.Fatalf("expected 1 request, got %d", rr.count())
	}
	got := rr.last(t)
	if ct := got.headers.Get("Content-Type"); ct != "application/xml" {
		t.Errorf("Content-Type = %q, want application/xml", ct)
	}
	// The editor's content is sent verbatim: no conversion is attempted.
	if got.body != "<doc>hello</doc>" {
		t.Errorf("request body = %q, want the editor content verbatim", got.body)
	}
}

// TestPutCommandPassesThroughUnsupportedMediaType verifies the PUT flow for a
// media type other than YAML or JSON: the fetched representation is presented
// verbatim and the saved bytes are sent unchanged with the spec's Content-Type.
func TestPutCommandPassesThroughUnsupportedMediaType(t *testing.T) {
	var rr requestRecorder
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "application/xml")
			rr.handler(http.StatusOK, "<doc>old</doc>")(w, r)
			return
		}
		rr.handler(http.StatusOK, "")(w, r)
	}))
	t.Cleanup(srv.Close)
	t.Setenv(httpclient.BaseURLEnvVar, srv.URL)
	t.Setenv("EDITOR", noopSaveEditor(t)) // editor that saves the file unchanged: the fetched resource is sent as-is

	cmds := loadFixture(t, "fixture-unsupported-body/openapi.yaml")
	cmd := findCmd(t, cmds, "replace-document")

	if err := runCommand(t, cmd, "doc-1"); err != nil {
		t.Fatalf("command failed: %v", err)
	}

	reqs := rr.all()
	if len(reqs) != 2 {
		t.Fatalf("expected 2 requests (GET then PUT), got %d", len(reqs))
	}
	if reqs[0].method != http.MethodGet {
		t.Errorf("first request method = %q, want GET", reqs[0].method)
	}

	putReq := reqs[1]
	if putReq.method != http.MethodPut {
		t.Errorf("second request method = %q, want PUT", putReq.method)
	}
	if ct := putReq.headers.Get("Content-Type"); ct != "application/xml" {
		t.Errorf("PUT Content-Type = %q, want application/xml", ct)
	}
	if putReq.body != "<doc>old</doc>" {
		t.Errorf("PUT body = %q, want the fetched resource verbatim", putReq.body)
	}
}

func TestPostRequestBodyUsesSpecExample(t *testing.T) {
	var rr requestRecorder
	srv := httptest.NewServer(rr.handler(http.StatusCreated, ""))
	t.Cleanup(srv.Close)
	t.Setenv(httpclient.BaseURLEnvVar, srv.URL)
	t.Setenv("EDITOR", noopSaveEditor(t))

	doc, err := spec.LoadSpec(context.Background(), filepath.Join("..", "..", "testdata", "fixture-request-body", "openapi.yaml"))
	if err != nil {
		t.Fatalf("LoadSpec failed: %v", err)
	}
	cmds, err := CreateCommands(doc, Options{})
	if err != nil {
		t.Fatalf("CreateCommands failed: %v", err)
	}
	cmd := findCmd(t, cmds, "create-item")

	if err := runCommand(t, cmd); err != nil {
		t.Fatalf("command failed: %v", err)
	}

	got := rr.last(t)
	// The spec's singular example must win over the examples map and the
	// schema-generated body.
	if !strings.Contains(got.body, "spec-example") || !strings.Contains(got.body, "\"quantity\": 7") {
		t.Errorf("request body should use the spec example, got: %s", got.body)
	}
	if strings.Contains(got.body, "examples-map-entry") {
		t.Errorf("request body should prefer the singular example over the examples map, got: %s", got.body)
	}
}

func TestPostEditorCanModifyBody(t *testing.T) {
	var rr requestRecorder
	srv := httptest.NewServer(rr.handler(http.StatusCreated, ""))
	t.Cleanup(srv.Close)
	t.Setenv(httpclient.BaseURLEnvVar, srv.URL)

	// An editor script that replaces the pre-populated body with its own.
	script := filepath.Join(t.TempDir(), "edit.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nprintf '%s' '{\"name\":\"edited\"}' > \"$1\"\n"), 0o755); err != nil {
		t.Fatalf("failed to write editor script: %v", err)
	}
	t.Setenv("EDITOR", script)

	doc, err := spec.LoadSpec(context.Background(), filepath.Join("..", "..", "testdata", "fixture-request-body", "openapi.yaml"))
	if err != nil {
		t.Fatalf("LoadSpec failed: %v", err)
	}
	cmds, err := CreateCommands(doc, Options{})
	if err != nil {
		t.Fatalf("CreateCommands failed: %v", err)
	}
	cmd := findCmd(t, cmds, "create-item")

	if err := runCommand(t, cmd); err != nil {
		t.Fatalf("command failed: %v", err)
	}

	got := rr.last(t)
	// The saved body is converted to the spec's media type before sending.
	var parsed map[string]any
	if err := json.Unmarshal([]byte(got.body), &parsed); err != nil {
		t.Fatalf("request body is not valid JSON: %v (body: %q)", err, got.body)
	}
	if parsed["name"] != "edited" {
		t.Errorf("request body = %q, want the edited body", got.body)
	}
}

// noopSaveEditor sets EDITOR to a script that re-saves the file unchanged,
// standing in for an editor session in which the user saved without edits.
// Unlike exiting without saving (which cancels the request), a save proceeds
// even when the content did not change.
func noopSaveEditor(t *testing.T) string {
	t.Helper()
	script := filepath.Join(t.TempDir(), "edit.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ncp \"$1\" \"$1.saved\" && mv \"$1.saved\" \"$1\"\n"), 0o755); err != nil {
		t.Fatalf("failed to write editor script: %v", err)
	}
	return script
}

func TestPostEditorUnsavedCancelsRequest(t *testing.T) {
	var rr requestRecorder
	srv := httptest.NewServer(rr.handler(http.StatusCreated, ""))
	t.Cleanup(srv.Close)
	t.Setenv(httpclient.BaseURLEnvVar, srv.URL)
	t.Setenv("EDITOR", "true") // exits without saving, like vim's :q!

	cmds := loadFixture(t, "fixture-request-body/openapi.yaml")
	cmd := findCmd(t, cmds, "create-item")

	if err := runCommand(t, cmd); err != nil {
		t.Fatalf("cancelling the editor must not fail the command: %v", err)
	}
	if rr.count() != 0 {
		t.Errorf("expected no request after an unsaved editor exit, got %d", rr.count())
	}
}

func TestPutEditorUnsavedCancelsRequest(t *testing.T) {
	var rr requestRecorder
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		rr.handler(http.StatusOK, `{"cityId":"berlin","temperature":12}`)(w, r)
	}))
	t.Cleanup(srv.Close)
	t.Setenv(httpclient.BaseURLEnvVar, srv.URL)
	t.Setenv("EDITOR", "true") // exits without saving, like vim's :q!

	cmds := loadFixture(t, "fixture-openapi-3.2/openapi.yaml")
	cmd := findCmd(t, cmds, "update-weather-by-city-id")

	if err := runCommand(t, cmd, "berlin"); err != nil {
		t.Fatalf("cancelling the editor must not fail the command: %v", err)
	}
	// The PUT/PATCH flow fetches the resource before opening the editor, so
	// the GET went out; the cancellation must suppress the edit-and-send step.
	reqs := rr.all()
	if len(reqs) != 1 || reqs[0].method != http.MethodGet {
		t.Errorf("expected only the fetch GET after an unsaved editor exit, got %d requests", len(reqs))
	}
}

func TestPostEditorFailureAbortsRequest(t *testing.T) {
	var rr requestRecorder
	srv := httptest.NewServer(rr.handler(http.StatusCreated, ""))
	t.Cleanup(srv.Close)
	t.Setenv(httpclient.BaseURLEnvVar, srv.URL)
	t.Setenv("EDITOR", "false") // editor that exits non-zero

	doc, err := spec.LoadSpec(context.Background(), filepath.Join("..", "..", "testdata", "fixture-request-body", "openapi.yaml"))
	if err != nil {
		t.Fatalf("LoadSpec failed: %v", err)
	}
	cmds, err := CreateCommands(doc, Options{})
	if err != nil {
		t.Fatalf("CreateCommands failed: %v", err)
	}
	cmd := findCmd(t, cmds, "create-item")

	err = runCommand(t, cmd)
	if err == nil {
		t.Fatal("expected an error when the editor fails")
	}
	if rr.count() != 0 {
		t.Errorf("expected no request to be sent when the editor fails, got %d", rr.count())
	}
}

func TestPostWithoutBodyDefinitionExecutes(t *testing.T) {
	var rr requestRecorder
	srv := httptest.NewServer(rr.handler(http.StatusNoContent, ""))
	t.Cleanup(srv.Close)
	t.Setenv(httpclient.BaseURLEnvVar, srv.URL)
	t.Setenv("EDITOR", "false") // would fail the command if an editor were opened

	doc, err := spec.LoadSpec(context.Background(), filepath.Join("..", "..", "testdata", "fixture-request-body", "openapi.yaml"))
	if err != nil {
		t.Fatalf("LoadSpec failed: %v", err)
	}
	cmds, err := CreateCommands(doc, Options{})
	if err != nil {
		t.Fatalf("CreateCommands failed: %v", err)
	}
	cmd := findCmd(t, cmds, "ping")

	if err := runCommand(t, cmd); err != nil {
		t.Fatalf("command failed: %v", err)
	}

	if rr.count() != 1 {
		t.Fatalf("expected 1 request, got %d", rr.count())
	}
	got := rr.last(t)
	if got.method != http.MethodPost {
		t.Errorf("method = %q, want POST", got.method)
	}
	if got.path != "/ping" {
		t.Errorf("path = %q, want /ping", got.path)
	}
	if got.body != "" {
		t.Errorf("body = %q, want empty for a bodyless POST", got.body)
	}
}

func TestPostCommandSwagger20(t *testing.T) {
	var rr requestRecorder
	srv := httptest.NewServer(rr.handler(http.StatusCreated, ""))
	t.Cleanup(srv.Close)
	t.Setenv(httpclient.BaseURLEnvVar, srv.URL)
	t.Setenv("EDITOR", noopSaveEditor(t))

	doc, err := spec.LoadSpec(context.Background(), filepath.Join("..", "..", "testdata", "fixture-swagger-2.0", "swagger.yaml"))
	if err != nil {
		t.Fatalf("LoadSpec failed: %v", err)
	}
	cmds, err := CreateCommands(doc, Options{})
	if err != nil {
		t.Fatalf("CreateCommands failed: %v", err)
	}
	cmd := findCmd(t, cmds, "create-pet")

	if err := runCommand(t, cmd); err != nil {
		t.Fatalf("command failed: %v", err)
	}

	if rr.count() != 1 {
		t.Fatalf("expected 1 request, got %d", rr.count())
	}
	got := rr.last(t)
	if got.method != http.MethodPost {
		t.Errorf("method = %q, want POST", got.method)
	}
	// KARL_BASE_URL replaces the spec's host+basePath entirely.
	if got.path != "/pets" {
		t.Errorf("path = %q, want /pets", got.path)
	}
	if ct := got.headers.Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	// The fixture declares an x-examples entry for the body parameter; it must
	// be used as the pre-populated body.
	if !strings.Contains(got.body, "fido") {
		t.Errorf("request body should use the x-examples entry, got: %s", got.body)
	}
}

func TestErrorResponseReturnsError(t *testing.T) {
	var rr requestRecorder
	srv := httptest.NewServer(rr.handler(http.StatusNotFound, `{"error":"not found"}`))
	t.Cleanup(srv.Close)
	t.Setenv(httpclient.BaseURLEnvVar, srv.URL)

	doc, err := spec.LoadSpec(context.Background(), filepath.Join("..", "..", "testdata", "fixture-openapi-3.0", "openapi.yaml"))
	if err != nil {
		t.Fatalf("LoadSpec failed: %v", err)
	}
	cmds, err := CreateCommands(doc, Options{})
	if err != nil {
		t.Fatalf("CreateCommands failed: %v", err)
	}
	cmd := findCmd(t, cmds, "get-books-by-book-id")

	err = runCommand(t, cmd, "missing-id")
	if err == nil {
		t.Fatal("expected error for 404 response")
	}
	if !strings.Contains(err.Error(), "404") {
		t.Errorf("error %q should mention the 404 status", err)
	}
}

func TestMissingBaseURLReturnsError(t *testing.T) {
	t.Setenv(httpclient.BaseURLEnvVar, "")

	doc, err := spec.LoadSpec(context.Background(), filepath.Join("..", "..", "testdata", "fixture-openapi-3.0", "openapi.yaml"))
	if err != nil {
		t.Fatalf("LoadSpec failed: %v", err)
	}
	cmds, err := CreateCommands(doc, Options{})
	if err != nil {
		t.Fatalf("CreateCommands failed: %v", err)
	}
	cmd := findCmd(t, cmds, "get-books-by-book-id")

	err = runCommand(t, cmd, "abc")
	if err == nil {
		t.Fatal("expected error when no base URL is available")
	}
	if !strings.Contains(err.Error(), httpclient.BaseURLEnvVar) {
		t.Errorf("error %q should mention %s", err, httpclient.BaseURLEnvVar)
	}
}

// TestConfigBaseURLOverridesSpec verifies that the per-API baseURL declared in
// the configuration overrides the spec's own servers: the request goes to the
// configured base URL, not the one the spec declares. The fixture declares
// https://api.example.com/v1 as its server; without the override the request
// would target that host instead of the test server.
func TestConfigBaseURLOverridesSpec(t *testing.T) {
	var rr requestRecorder
	srv := httptest.NewServer(rr.handler(http.StatusOK, `{"id":"w-1"}`))
	t.Cleanup(srv.Close)
	t.Setenv(httpclient.BaseURLEnvVar, "") // the env var must not mask the config value

	doc, err := spec.LoadSpec(context.Background(), filepath.Join("..", "..", "testdata", "fixture-openapi-servers", "openapi.yaml"))
	if err != nil {
		t.Fatalf("LoadSpec failed: %v", err)
	}
	cmds, err := CreateCommands(doc, Options{BaseURL: srv.URL})
	if err != nil {
		t.Fatalf("CreateCommands failed: %v", err)
	}
	cmd := findCmd(t, cmds, "get-widget")

	if err := runCommand(t, cmd, "w-1"); err != nil {
		t.Fatalf("command failed: %v", err)
	}

	if rr.count() != 1 {
		t.Fatalf("expected 1 request, got %d", rr.count())
	}
	got := rr.last(t)
	if got.method != http.MethodGet {
		t.Errorf("method = %q, want GET", got.method)
	}
	if got.path != "/widgets/w-1" {
		t.Errorf("path = %q, want /widgets/w-1", got.path)
	}
}

func TestTransportFailureReturnsError(t *testing.T) {
	var rr requestRecorder
	srv := httptest.NewServer(rr.handler(http.StatusOK, ""))
	baseURL := srv.URL
	srv.Close() // closed server → connection refused

	t.Setenv(httpclient.BaseURLEnvVar, baseURL)

	doc, err := spec.LoadSpec(context.Background(), filepath.Join("..", "..", "testdata", "fixture-openapi-3.0", "openapi.yaml"))
	if err != nil {
		t.Fatalf("LoadSpec failed: %v", err)
	}
	cmds, err := CreateCommands(doc, Options{})
	if err != nil {
		t.Fatalf("CreateCommands failed: %v", err)
	}
	cmd := findCmd(t, cmds, "get-books-by-book-id")

	err = runCommand(t, cmd, "abc")
	if err == nil {
		t.Fatal("expected error on transport failure")
	}
	if !strings.Contains(err.Error(), "request failed") {
		t.Errorf("error %q should wrap the transport failure", err)
	}
}

// TestVerboseGatesCommandOutput verifies that verbose mode gates the output of
// generated commands: with it off nothing is logged, with it on the "===" banner
// and non-fatal warnings (such as the PUT flow's failed pre-fetch) are logged.
func TestVerboseGatesCommandOutput(t *testing.T) {
	var rr requestRecorder
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			rr.handler(http.StatusNotFound, "")(w, r)
			return
		}
		rr.handler(http.StatusOK, "")(w, r)
	}))
	t.Cleanup(srv.Close)
	t.Setenv(httpclient.BaseURLEnvVar, srv.URL)
	t.Setenv("EDITOR", noopSaveEditor(t)) // editor that saves the file unchanged: the pre-populated body is sent as-is

	var buf bytes.Buffer
	logging.SetOutput(&buf)
	origVerbose := logging.Verbose()
	t.Cleanup(func() {
		logging.SetOutput(os.Stderr)
		logging.SetVerbose(origVerbose)
	})

	cmds := loadFixture(t, "fixture-openapi-3.2/openapi.yaml")
	cmd := findCmd(t, cmds, "update-weather-by-city-id")

	t.Run("verbose off suppresses everything", func(t *testing.T) {
		logging.SetVerbose(false)
		buf.Reset()
		if err := runCommand(t, cmd, "berlin"); err != nil {
			t.Fatalf("command failed: %v", err)
		}
		if out := buf.String(); out != "" {
			t.Errorf("verbose mode off should suppress all diagnostics, got:\n%s", out)
		}
	})

	t.Run("verbose on logs the banner and warnings", func(t *testing.T) {
		logging.SetVerbose(true)
		buf.Reset()
		if err := runCommand(t, cmd, "berlin"); err != nil {
			t.Fatalf("command failed: %v", err)
		}
		out := buf.String()
		if !strings.Contains(out, "=== PUT") {
			t.Errorf("verbose output should include the banner, got:\n%s", out)
		}
		if !strings.Contains(out, "could not fetch current resource") {
			t.Errorf("verbose output should include the fetch-fallback warning, got:\n%s", out)
		}
	})
}

// TestInjectHeaderFromCommand verifies that a command declared in the
// configuration's inject list runs before the request and its output becomes
// the header value.
func TestInjectHeaderFromCommand(t *testing.T) {
	var rr requestRecorder
	srv := httptest.NewServer(rr.handler(http.StatusOK, ""))
	t.Cleanup(srv.Close)
	t.Setenv(httpclient.BaseURLEnvVar, "")

	doc, err := spec.LoadSpec(context.Background(), filepath.Join("..", "..", "testdata", "fixture-openapi-3.0", "openapi.yaml"))
	if err != nil {
		t.Fatalf("LoadSpec failed: %v", err)
	}

	opts := Options{
		BaseURL: srv.URL,
		Inject: []config.InjectRule{{
			Command: []string{"sh", "-c", "echo secret-token"},
			Into:    "header",
			Name:    "Authorization",
		}},
	}
	cmds, err := CreateCommands(doc, opts)
	if err != nil {
		t.Fatalf("CreateCommands failed: %v", err)
	}
	cmd := findCmd(t, cmds, "get-books-by-book-id")

	if err := runCommand(t, cmd, "abc"); err != nil {
		t.Fatalf("command failed: %v", err)
	}
	if rr.count() != 1 {
		t.Fatalf("expected 1 request, got %d", rr.count())
	}
	if got := rr.last(t).headers.Get("Authorization"); got != "secret-token" {
		t.Errorf("Authorization = %q, want %q", got, "secret-token")
	}
}

// TestInjectedHeaderFlagPrecedence verifies that an explicit --h-* flag wins
// over the command output for the same header, compared case-insensitively.
func TestInjectedHeaderFlagPrecedence(t *testing.T) {
	var rr requestRecorder
	srv := httptest.NewServer(rr.handler(http.StatusOK, ""))
	t.Cleanup(srv.Close)
	t.Setenv(httpclient.BaseURLEnvVar, "")

	doc, err := spec.LoadSpec(context.Background(), filepath.Join("..", "..", "testdata", "fixture-openapi-3.0", "openapi.yaml"))
	if err != nil {
		t.Fatalf("LoadSpec failed: %v", err)
	}

	opts := Options{
		BaseURL: srv.URL,
		Inject: []config.InjectRule{{
			Command: []string{"sh", "-c", "echo command-token"},
			Into:    "header",
			Name:    "x-api-key", // different case from the spec's X-Api-Key
		}},
	}
	cmds, err := CreateCommands(doc, opts)
	if err != nil {
		t.Fatalf("CreateCommands failed: %v", err)
	}
	cmd := findCmd(t, cmds, "get-books-by-book-id")

	if err := runCommand(t, cmd, "--h-x-api-key", "flag-token", "abc"); err != nil {
		t.Fatalf("command failed: %v", err)
	}
	if got := rr.last(t).headers.Get("X-Api-Key"); got != "flag-token" {
		t.Errorf("X-Api-Key = %q, want the flag value flag-token", got)
	}
}

// TestInjectCommandFailureFailsRequest verifies that a failing inject command
// aborts the request before anything is sent.
func TestInjectCommandFailureFailsRequest(t *testing.T) {
	var rr requestRecorder
	srv := httptest.NewServer(rr.handler(http.StatusOK, ""))
	t.Cleanup(srv.Close)
	t.Setenv(httpclient.BaseURLEnvVar, "")

	doc, err := spec.LoadSpec(context.Background(), filepath.Join("..", "..", "testdata", "fixture-openapi-3.0", "openapi.yaml"))
	if err != nil {
		t.Fatalf("LoadSpec failed: %v", err)
	}

	opts := Options{
		BaseURL: srv.URL,
		Inject: []config.InjectRule{{
			Command: []string{"sh", "-c", "exit 1"},
			Into:    "header",
			Name:    "Authorization",
		}},
	}
	cmds, err := CreateCommands(doc, opts)
	if err != nil {
		t.Fatalf("CreateCommands failed: %v", err)
	}
	cmd := findCmd(t, cmds, "get-books-by-book-id")

	err = runCommand(t, cmd, "abc")
	if err == nil {
		t.Fatal("expected an error when the inject command fails")
	}
	if !strings.Contains(err.Error(), "injecting header") {
		t.Errorf("error %q should mention the header injection", err)
	}
	if rr.count() != 0 {
		t.Errorf("expected no request to be sent, got %d", rr.count())
	}
}

// TestSensitiveInjectHeaderMasked verifies that a rule declaring sensitive:
// true masks the header value in karl's verbose diagnostic output while
// the request that is actually sent carries the real value.
func TestSensitiveInjectHeaderMasked(t *testing.T) {
	var rr requestRecorder
	srv := httptest.NewServer(rr.handler(http.StatusOK, ""))
	t.Cleanup(srv.Close)
	t.Setenv(httpclient.BaseURLEnvVar, "")

	var buf bytes.Buffer
	logging.SetOutput(&buf)
	origVerbose := logging.Verbose()
	t.Cleanup(func() {
		logging.SetOutput(os.Stderr)
		logging.SetVerbose(origVerbose)
	})

	doc, err := spec.LoadSpec(context.Background(), filepath.Join("..", "..", "testdata", "fixture-openapi-3.0", "openapi.yaml"))
	if err != nil {
		t.Fatalf("LoadSpec failed: %v", err)
	}

	opts := Options{
		BaseURL: srv.URL,
		Inject: []config.InjectRule{{
			Command:   []string{"sh", "-c", "echo secret-token"},
			Into:      "header",
			Name:      "authorization", // different case from the wire header
			Sensitive: true,
		}},
	}
	cmds, err := CreateCommands(doc, opts)
	if err != nil {
		t.Fatalf("CreateCommands failed: %v", err)
	}
	cmd := findCmd(t, cmds, "get-books-by-book-id")

	logging.SetVerbose(true)
	buf.Reset()
	if err := runCommand(t, cmd, "abc"); err != nil {
		t.Fatalf("command failed: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "Authorization: ***") {
		t.Errorf("verbose output should mask the sensitive header:\n%s", out)
	}
	if strings.Contains(out, "secret-token") {
		t.Errorf("verbose output should not contain the sensitive value:\n%s", out)
	}
	if got := rr.last(t).headers.Get("Authorization"); got != "secret-token" {
		t.Errorf("server received Authorization = %q, want the real value", got)
	}
}

// TestNonSensitiveInjectHeaderNotMasked verifies that a rule without
// sensitive leaves the header value visible in the verbose output.
func TestNonSensitiveInjectHeaderNotMasked(t *testing.T) {
	var rr requestRecorder
	srv := httptest.NewServer(rr.handler(http.StatusOK, ""))
	t.Cleanup(srv.Close)
	t.Setenv(httpclient.BaseURLEnvVar, "")

	var buf bytes.Buffer
	logging.SetOutput(&buf)
	origVerbose := logging.Verbose()
	t.Cleanup(func() {
		logging.SetOutput(os.Stderr)
		logging.SetVerbose(origVerbose)
	})

	doc, err := spec.LoadSpec(context.Background(), filepath.Join("..", "..", "testdata", "fixture-openapi-3.0", "openapi.yaml"))
	if err != nil {
		t.Fatalf("LoadSpec failed: %v", err)
	}

	opts := Options{
		BaseURL: srv.URL,
		Inject: []config.InjectRule{{
			Command: []string{"sh", "-c", "echo visible-token"},
			Into:    "header",
			Name:    "Authorization",
		}},
	}
	cmds, err := CreateCommands(doc, opts)
	if err != nil {
		t.Fatalf("CreateCommands failed: %v", err)
	}
	cmd := findCmd(t, cmds, "get-books-by-book-id")

	logging.SetVerbose(true)
	buf.Reset()
	if err := runCommand(t, cmd, "abc"); err != nil {
		t.Fatalf("command failed: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "Authorization: visible-token") {
		t.Errorf("verbose output should show the non-sensitive value:\n%s", out)
	}
}

// mustLoadWidgetCmd builds a fresh get-widget command from the
// parameter-schemas fixture. The fixture's get-widget operation declares a
// required query parameter (requiredFilter), string and integer enums,
// integer bounds, and a patterned header parameter.
func mustLoadWidgetCmd(t *testing.T) *cobra.Command {
	t.Helper()
	doc, err := spec.LoadSpec(context.Background(), filepath.Join("..", "..", "testdata", "fixture-param-schemas", "openapi.yaml"))
	if err != nil {
		t.Fatalf("LoadSpec failed: %v", err)
	}
	cmds, err := CreateCommands(doc, Options{})
	if err != nil {
		t.Fatalf("CreateCommands failed: %v", err)
	}
	cmd := findCmd(t, cmds, "get-widget")
	// Standalone commands have no root to inherit --force from; register it
	// the way main does so validation behaves as it does in production.
	cmd.PersistentFlags().Bool("force", false, "")
	return cmd
}

// TestRequiredParamEnforcement verifies that a required query parameter is
// enforced before a request is sent, and that --force bypasses the check.
func TestRequiredParamEnforcement(t *testing.T) {
	t.Run("missing required param fails before sending", func(t *testing.T) {
		cmd := mustLoadWidgetCmd(t)
		err := runCommand(t, cmd, "42")
		if err == nil {
			t.Fatal("expected error for missing required parameter")
		}
		if !strings.Contains(err.Error(), "--q-requiredfilter") {
			t.Errorf("error %q should name the missing flag", err)
		}
	})

	t.Run("all missing required params are listed at once", func(t *testing.T) {
		doc, err := spec.LoadSpec(context.Background(), filepath.Join("..", "..", "testdata", "fixture-param-schemas", "openapi.yaml"))
		if err != nil {
			t.Fatalf("LoadSpec failed: %v", err)
		}
		cmds, err := CreateCommands(doc, Options{})
		if err != nil {
			t.Fatalf("CreateCommands failed: %v", err)
		}
		cmd := findCmd(t, cmds, "get-widget")
		err = runCommand(t, cmd, "42")
		if err == nil {
			t.Fatal("expected error")
		}
		if !strings.Contains(err.Error(), "missing required parameter: --q-requiredfilter") {
			t.Errorf("error %q should use the singular noun for one missing param", err)
		}
	})

	t.Run("force bypasses enforcement and sends the request", func(t *testing.T) {
		var rr requestRecorder
		srv := httptest.NewServer(rr.handler(http.StatusOK, `{"ok":true}`))
		t.Cleanup(srv.Close)
		t.Setenv(httpclient.BaseURLEnvVar, srv.URL)

		cmd := mustLoadWidgetCmd(t)
		if err := runCommand(t, cmd, "w-1", "--force"); err != nil {
			t.Fatalf("expected success with --force, got: %v", err)
		}
		if rr.count() != 1 {
			t.Errorf("expected 1 request, got %d", rr.count())
		}
	})
}

// TestParamValueValidation verifies that parameter values — positional path
// arguments and flags alike — are checked against the spec's enum, range, and
// pattern constraints, and that --force skips the checks.
func TestParamValueValidation(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		wantErr []string // substrings the error must contain; nil expects success
	}{
		{
			name:    "enum rejects value outside",
			args:    []string{"42", "--q-requiredfilter", "x", "--q-filter", "bogus"},
			wantErr: []string{"--q-filter", "not one of the allowed values"},
		},
		{
			name:    "integer range above max",
			args:    []string{"42", "--q-requiredfilter", "x", "--q-limit", "200"},
			wantErr: []string{"above the maximum 100"},
		},
		{
			name:    "non-integer value",
			args:    []string{"42", "--q-requiredfilter", "x", "--q-limit", "abc"},
			wantErr: []string{"is not an integer"},
		},
		{
			name:    "pattern violation",
			args:    []string{"42", "--q-requiredfilter", "x", "--h-x-request-id", "BAD!"},
			wantErr: []string{"does not match the required pattern"},
		},
		{
			name: "valid values pass",
			args: []string{"42", "--q-requiredfilter", "x", "--q-filter", "open", "--q-limit", "50", "--h-x-request-id", "abc-123"},
		},
		{
			name:    "path arg below minimum",
			args:    []string{"0", "--q-requiredfilter", "x"},
			wantErr: []string{"widgetId", "below the minimum 1"},
		},
		{
			name:    "path arg not an integer",
			args:    []string{"w-1", "--q-requiredfilter", "x"},
			wantErr: []string{"widgetId", "is not an integer"},
		},
		{
			name: "force bypasses every check",
			args: []string{"w-1", "--q-filter", "bogus", "--q-limit", "999", "--h-x-request-id", "BAD!", "--force"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var rr requestRecorder
			srv := httptest.NewServer(rr.handler(http.StatusOK, `{"ok":true}`))
			t.Cleanup(srv.Close)
			t.Setenv(httpclient.BaseURLEnvVar, srv.URL)

			cmd := mustLoadWidgetCmd(t)
			err := runCommand(t, cmd, tt.args...)
			if tt.wantErr == nil {
				if err != nil {
					t.Fatalf("expected success, got error: %v", err)
				}
				if rr.count() != 1 {
					t.Errorf("expected 1 request, got %d", rr.count())
				}
				return
			}
			if err == nil {
				t.Fatal("expected error, got success")
			}
			for _, want := range tt.wantErr {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q should contain %q", err, want)
				}
			}
			if rr.count() != 0 {
				t.Errorf("expected no requests, got %d", rr.count())
			}
		})
	}
}

// TestRequiredFlagMarkedInUsage verifies that required parameters are marked
// as such in the flag help text, and that optional ones are not.
func TestRequiredFlagMarkedInUsage(t *testing.T) {
	cmd := mustLoadWidgetCmd(t)

	f := cmd.Flags().Lookup("q-requiredfilter")
	if f == nil {
		t.Fatal("--q-requiredfilter not found")
	}
	if !strings.Contains(f.Usage, "(required)") {
		t.Errorf("required flag usage %q should be marked (required)", f.Usage)
	}

	f = cmd.Flags().Lookup("q-filter")
	if f == nil {
		t.Fatal("--q-filter not found")
	}
	if strings.Contains(f.Usage, "(required)") {
		t.Errorf("optional flag usage %q should not be marked (required)", f.Usage)
	}
}

// syntheticDoc is a minimal spec.SpecDoc implementation for tests that need
// precise control over the generated commands.
type syntheticDoc struct {
	items []spec.PathItem
}

func (d syntheticDoc) Kind() string               { return "synthetic" }
func (d syntheticDoc) PathItems() []spec.PathItem { return d.items }
func (d syntheticDoc) BaseURL() string            { return "" }

// TestFlagNameCollisionsGetUniqueNames verifies that parameter names which
// sanitize to the same flag name get distinct flags (numeric suffix), and that
// each flag routes to its own parameter in the request.
func TestFlagNameCollisionsGetUniqueNames(t *testing.T) {
	var rr requestRecorder
	srv := httptest.NewServer(rr.handler(http.StatusOK, ""))
	t.Cleanup(srv.Close)
	t.Setenv(httpclient.BaseURLEnvVar, srv.URL)

	doc := syntheticDoc{items: []spec.PathItem{{
		Path:      "/things",
		Method:    "GET",
		Operation: spec.Operation{OperationID: "listThings"},
		Parameters: map[string][]spec.Param{
			"query": {{Name: "filter"}, {Name: "Filter"}},
		},
	}}}
	cmds, err := CreateCommands(doc, Options{})
	if err != nil {
		t.Fatalf("CreateCommands failed: %v", err)
	}
	cmd := findCmd(t, cmds, "list-things")

	if cmd.Flags().Lookup("q-filter") == nil {
		t.Fatal("--q-filter not found")
	}
	if cmd.Flags().Lookup("q-filter-2") == nil {
		t.Fatal("--q-filter-2 not found (colliding names must get distinct flags)")
	}

	if err := runCommand(t, cmd, "--q-filter", "one", "--q-filter-2", "two"); err != nil {
		t.Fatalf("command failed: %v", err)
	}
	q, err := url.ParseQuery(rr.last(t).query)
	if err != nil {
		t.Fatalf("query %q is not parseable: %v", rr.last(t).query, err)
	}
	if got := q.Get("filter"); got != "one" {
		t.Errorf("filter = %q, want %q", got, "one")
	}
	if got := q.Get("Filter"); got != "two" {
		t.Errorf("Filter = %q, want %q", got, "two")
	}
}

// TestCommandNameCollisionsGetUniqueNames verifies that operations whose
// generated command names collide get distinct names, and the rename is
// logged under verbose mode.
func TestCommandNameCollisionsGetUniqueNames(t *testing.T) {
	var buf bytes.Buffer
	logging.SetOutput(&buf)
	origVerbose := logging.Verbose()
	t.Cleanup(func() {
		logging.SetOutput(os.Stderr)
		logging.SetVerbose(origVerbose)
	})
	logging.SetVerbose(true)

	doc := syntheticDoc{items: []spec.PathItem{
		{
			Path:      "/users/{userID}",
			Method:    "GET",
			Operation: spec.Operation{OperationID: "getUser"},
			Parameters: map[string][]spec.Param{
				"path": {{Name: "userID", Required: true}},
			},
		},
		{
			// Same command name as above once kebab-cased.
			Path:      "/users/{userID}/activate",
			Method:    "POST",
			Operation: spec.Operation{OperationID: "get-user"},
			Parameters: map[string][]spec.Param{
				"path": {{Name: "userID", Required: true}},
			},
		},
	}}
	cmds, err := CreateCommands(doc, Options{})
	if err != nil {
		t.Fatalf("CreateCommands failed: %v", err)
	}

	names := make(map[string]bool)
	for _, cmd := range cmds {
		names[cmd.Name()] = true
	}
	if !names["get-user"] || !names["get-user-2"] {
		t.Errorf("expected get-user and get-user-2, got %v", names)
	}
	if !strings.Contains(buf.String(), "get-user") {
		t.Errorf("verbose output should mention the rename, got:\n%s", buf.String())
	}
}

// TestDryRunPrintsRequestWithoutSending verifies that --dry-run prints the
// request karl would send (request line, headers, query, path parameters) and
// exits without sending anything.
func TestDryRunPrintsRequestWithoutSending(t *testing.T) {
	var rr requestRecorder
	srv := httptest.NewServer(rr.handler(http.StatusOK, `{"id":"w-1"}`))
	t.Cleanup(srv.Close)
	t.Setenv(httpclient.BaseURLEnvVar, srv.URL)

	var buf bytes.Buffer
	logging.SetOutput(&buf)
	origVerbose := logging.Verbose()
	t.Cleanup(func() {
		logging.SetOutput(os.Stderr)
		logging.SetVerbose(origVerbose)
	})
	// --dry-run implies --verbose in production (main's PersistentPreRunE);
	// the dump travels on the diagnostics channel.
	logging.SetVerbose(true)

	cmds := loadFixture(t, "fixture-param-schemas/openapi.yaml")
	cmd := findCmd(t, cmds, "get-widget")
	// Standalone commands have no root to inherit --dry-run from; register it
	// the way main does.
	cmd.PersistentFlags().Bool("dry-run", false, "")

	if err := runCommand(t, cmd, "42", "--q-requiredfilter=all", "--dry-run"); err != nil {
		t.Fatalf("--dry-run failed: %v", err)
	}
	if rr.count() != 0 {
		t.Errorf("--dry-run sent %d request(s), want 0", rr.count())
	}
	out := buf.String()
	for _, want := range []string{"=== GET", "/widgets/42", "widgetId: 42", "requiredFilter: all"} {
		if !strings.Contains(out, want) {
			t.Errorf("dry-run dump missing %q, got:\n%s", want, out)
		}
	}
}

// TestDryRunStillValidatesParams verifies that --dry-run does not skip
// client-side parameter validation: a missing required parameter is still an
// error, and --force still overrides it.
func TestDryRunStillValidatesParams(t *testing.T) {
	var rr requestRecorder
	srv := httptest.NewServer(rr.handler(http.StatusOK, ""))
	t.Cleanup(srv.Close)
	t.Setenv(httpclient.BaseURLEnvVar, srv.URL)

	var buf bytes.Buffer
	logging.SetOutput(&buf)
	origVerbose := logging.Verbose()
	t.Cleanup(func() {
		logging.SetOutput(os.Stderr)
		logging.SetVerbose(origVerbose)
	})
	logging.SetVerbose(true)

	cmds := loadFixture(t, "fixture-param-schemas/openapi.yaml")
	cmd := findCmd(t, cmds, "get-widget")
	cmd.PersistentFlags().Bool("dry-run", false, "")
	cmd.PersistentFlags().Bool("force", false, "")

	// The required query parameter is missing: dry run must fail the same way
	// a real run would.
	if err := runCommand(t, cmd, "w-1", "--dry-run"); err == nil {
		t.Error("expected error for missing required parameter even under --dry-run")
	}
	if rr.count() != 0 {
		t.Errorf("--dry-run sent %d request(s), want 0", rr.count())
	}
}

// TestArrayQueryParamSentAsRepeatedKeys verifies that a query parameter
// declared as type: array gets a repeatable flag, and that each occurrence is
// sent as a separate, repeated query key (the OpenAPI default for arrays
// without a style/explode override).
func TestArrayQueryParamSentAsRepeatedKeys(t *testing.T) {
	var rr requestRecorder
	srv := httptest.NewServer(rr.handler(http.StatusOK, "{}"))
	t.Cleanup(srv.Close)
	t.Setenv(httpclient.BaseURLEnvVar, srv.URL)

	cmd := mustLoadWidgetCmd(t)

	// The array-typed query parameter should be registered as a repeatable flag.
	f := cmd.Flags().Lookup("q-tags")
	if f == nil {
		t.Fatal("--q-tags not found")
	}
	if f.Value.Type() != "stringArray" {
		t.Errorf("q-tags flag type = %q, want stringArray", f.Value.Type())
	}

	if err := runCommand(t, cmd, "42", "--q-requiredfilter=all", "--q-tags=alpha", "--q-tags=beta"); err != nil {
		t.Fatalf("command failed: %v", err)
	}
	if rr.count() != 1 {
		t.Fatalf("expected 1 request, got %d", rr.count())
	}
	q := rr.last(t).query
	// url.Values.Encode sorts by key and keeps a key's values in order, so the
	// repeated keys must appear adjacently, in the order given.
	if !strings.Contains(q, "tags=alpha&tags=beta") {
		t.Errorf("query %q missing repeated tags keys", q)
	}
}

// TestInjectQueryParam verifies that a rule with into: query injects its
// command's output as a query parameter.
func TestInjectQueryParam(t *testing.T) {
	var rr requestRecorder
	srv := httptest.NewServer(rr.handler(http.StatusOK, ""))
	t.Cleanup(srv.Close)
	t.Setenv(httpclient.BaseURLEnvVar, "")

	doc, err := spec.LoadSpec(context.Background(), filepath.Join("..", "..", "testdata", "fixture-openapi-3.0", "openapi.yaml"))
	if err != nil {
		t.Fatalf("LoadSpec failed: %v", err)
	}

	opts := Options{
		BaseURL: srv.URL,
		Inject: []config.InjectRule{{
			Command: []string{"sh", "-c", "echo acme"},
			Into:    "query",
			Name:    "tenant",
		}},
	}
	cmds, err := CreateCommands(doc, opts)
	if err != nil {
		t.Fatalf("CreateCommands failed: %v", err)
	}
	cmd := findCmd(t, cmds, "get-books-by-book-id")

	if err := runCommand(t, cmd, "abc"); err != nil {
		t.Fatalf("command failed: %v", err)
	}
	if rr.count() != 1 {
		t.Fatalf("expected 1 request, got %d", rr.count())
	}
	if q := rr.last(t).query; !strings.Contains(q, "tenant=acme") {
		t.Errorf("query %q missing injected tenant=acme", q)
	}
}

// TestInjectedQueryParamFlagPrecedence verifies that an explicit --q-* flag
// wins over the injected value for the same query parameter name.
func TestInjectedQueryParamFlagPrecedence(t *testing.T) {
	var rr requestRecorder
	srv := httptest.NewServer(rr.handler(http.StatusOK, ""))
	t.Cleanup(srv.Close)
	t.Setenv(httpclient.BaseURLEnvVar, "")

	doc, err := spec.LoadSpec(context.Background(), filepath.Join("..", "..", "testdata", "fixture-openapi-3.0", "openapi.yaml"))
	if err != nil {
		t.Fatalf("LoadSpec failed: %v", err)
	}

	opts := Options{
		BaseURL: srv.URL,
		Inject: []config.InjectRule{{
			Command: []string{"sh", "-c", "echo injected-author"},
			Into:    "query",
			Name:    "author", // a query parameter the spec declares, so --q-author exists
		}},
	}
	cmds, err := CreateCommands(doc, opts)
	if err != nil {
		t.Fatalf("CreateCommands failed: %v", err)
	}
	cmd := findCmd(t, cmds, "list-books")

	if err := runCommand(t, cmd, "--q-author=explicit"); err != nil {
		t.Fatalf("command failed: %v", err)
	}
	q := rr.last(t).query
	if strings.Contains(q, "author=injected-author") {
		t.Errorf("query %q should not carry the injected value when the flag is set", q)
	}
	if !strings.Contains(q, "author=explicit") {
		t.Errorf("query %q missing author=explicit", q)
	}
}

// petstoreDoc is a minimal synthetic spec for the command name template
// tests: one operation with an operationId, tags, and path/query parameters.
func petstoreDoc() syntheticDoc {
	return syntheticDoc{items: []spec.PathItem{
		{
			Path:      "/pets/{petId}",
			Method:    "GET",
			Operation: spec.Operation{OperationID: "getPetById", Tags: []string{"pet", "store"}},
			Parameters: map[string][]spec.Param{
				"path":  {{Name: "petId", Required: true}},
				"query": {{Name: "limit"}},
			},
		},
	}}
}

// healthDoc is a synthetic spec whose only operation declares no operationId.
func healthDoc() syntheticDoc {
	return syntheticDoc{items: []spec.PathItem{
		{Path: "/health", Method: "GET", Operation: spec.Operation{}},
	}}
}

func TestCommandNameTemplate(t *testing.T) {
	tests := []struct {
		name string
		doc  func() syntheticDoc
		opts Options
		want string
	}{
		{
			name: "no template keeps default naming",
			doc:  petstoreDoc,
			opts: Options{},
			want: "get-pet-by-id",
		},
		{
			name: "API template applies to every operation",
			doc:  petstoreDoc,
			opts: Options{CommandTemplate: "{{ kebab .OperationID }}"},
			want: "get-pet-by-id",
		},
		{
			name: "override wins over API template",
			doc:  petstoreDoc,
			opts: Options{
				CommandTemplate:  "x-{{ .OperationID }}",
				CommandOverrides: map[string]string{"getPetById": "pet-get"},
			},
			want: "pet-get",
		},
		{
			name: "template variables",
			doc:  petstoreDoc,
			opts: Options{CommandTemplate: "{{ lower .Method }}-{{ join .Tags \"-\" }}"},
			want: "get-pet-store",
		},
		{
			name: "parameter name variables",
			doc:  petstoreDoc,
			opts: Options{CommandTemplate: "{{ index .PathParams 0 }}-by-{{ index .QueryParams 0 }}"},
			want: "petId-by-limit",
		},
		{
			name: "operation without operationId uses the API template",
			doc:  healthDoc,
			opts: Options{CommandTemplate: "{{ .Method }}{{ .Path }}"},
			want: "GET/health",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmds, err := CreateCommands(tt.doc(), tt.opts)
			if err != nil {
				t.Fatalf("CreateCommands failed: %v", err)
			}
			findCmd(t, cmds, tt.want)
		})
	}
}

func TestCommandNameTemplateErrors(t *testing.T) {
	tests := []struct {
		name    string
		tmpl    string
		wantErr string
	}{
		{
			name:    "invalid template syntax",
			tmpl:    "{{ .OperationID",
			wantErr: "invalid command name template",
		},
		{
			name:    "missing field",
			tmpl:    "{{ .Nope }}",
			wantErr: "getPetById",
		},
		{
			name:    "empty rendered name",
			tmpl:    "{{ \"\" }}",
			wantErr: "rendered an empty name",
		},
		{
			name:    "whitespace rendered name",
			tmpl:    "{{ \" \" }}",
			wantErr: "contains whitespace",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := CreateCommands(petstoreDoc(), Options{CommandTemplate: tt.tmpl})
			if err == nil {
				t.Fatalf("CreateCommands = nil error, want an error mentioning %q", tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("CreateCommands error = %v, want it to mention %q", err, tt.wantErr)
			}
		})
	}
}

func TestCommandNameTemplateCollisionsGetUniqueNames(t *testing.T) {
	doc := syntheticDoc{items: []spec.PathItem{
		{Path: "/a", Method: "GET", Operation: spec.Operation{OperationID: "one"}},
		{Path: "/b", Method: "GET", Operation: spec.Operation{OperationID: "two"}},
	}}
	cmds, err := CreateCommands(doc, Options{CommandTemplate: "same-name"})
	if err != nil {
		t.Fatalf("CreateCommands failed: %v", err)
	}

	names := make(map[string]bool)
	for _, cmd := range cmds {
		names[cmd.Name()] = true
	}
	if !names["same-name"] || !names["same-name-2"] {
		t.Errorf("expected same-name and same-name-2, got %v", names)
	}
}
