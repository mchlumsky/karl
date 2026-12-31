package cmd

import (
	"testing"

	"github.com/mchlumsky/karl/internal/config"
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
