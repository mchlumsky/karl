package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"karl/internal/cache"
	"karl/internal/commands"
	"karl/internal/config"
	"karl/internal/httpclient"
	"karl/internal/inject"
	"karl/internal/logging"
	"karl/internal/spec"
)

// Version information, injected at build time via -ldflags (see .goreleaser.yaml).
var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

// specFiles lists the filenames to search for, in priority order.
var specFiles = []string{
	"openapi.json",
	"openapi.yaml",
	"swagger.json",
	"swagger.yaml",
}

func main() {
	rootCmd := &cobra.Command{
		Use:   "karl",
		Short: "A command-line client whose commands are generated at runtime from OpenAPI/Swagger specs",
		Long: `karl is a command-line client whose commands are generated dynamically at
runtime from an OpenAPI or Swagger specification.

Path parameters become positional arguments; query, header, and cookie
parameters become --q-, --h-, and --c- flags. The base URL comes from the
spec and can be overridden by the configuration's baseURL field or the
KARL_BASE_URL environment variable.

See the README for the full reference: configuration file, multiple APIs, injected
headers, logging, output, and environment variables.`,
		Example: `  # Query, header, and cookie parameters become prefixed flags
  karl get-pets --q-limit 10 --h-accept application/json --c-session abc123

  # Path parameters become positional arguments, ordered by appearance
  karl get-pet 42

  # Select an API declared in the configuration
  karl --api petstore get-pets

  # Override the base URL from the spec
  KARL_BASE_URL=https://staging.example.com karl get-pets`,
		// Report failures as the error message alone; without this cobra would
		// dump the full usage block (every generated subcommand included)
		// after each error. The root flag also silences usage for subcommand
		// errors, since ExecuteC checks the root's SilenceUsage too.
		SilenceUsage: true,
		// The root command has no operation of its own; running karl without a
		// subcommand prints help. It is made runnable so that cobra runs the
		// PersistentPreRunE hook (which validates --output-format and
		// --log-level) for that invocation too: a non-runnable root returns
		// the help sentinel before any hook runs, which would silently
		// swallow an invalid flag value. RunE prints the help itself and
		// returns nil, preserving the exit status of a bare invocation.
		RunE: func(cmd *cobra.Command, args []string) error {
			return cmd.Help()
		},
	}

	// Load and validate the configuration before doing anything else; a broken
	// configuration file is a hard error.
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	httpclient.SetTimeout(cfg.HTTPTimeout)

	// Resolve the log level before building the command tree so that
	// diagnostics emitted while the spec is loaded (e.g. a remote spec
	// fetch) are logged at the configured level. PersistentPreRunE resolves
	// it again once cobra has parsed the command line.
	if lvl, err := resolveLogLevel(preparseFlagValue(os.Args[1:], "log-level"), cfg.LogLevel); err == nil {
		logging.SetLevel(lvl)
	}

	// The --api flag chooses which of the APIs declared in the configuration
	// generates the command tree. Unlike --log-level, its value must be known
	// before the command tree is built, so it is read from the raw command
	// line arguments here; cobra parses the flag again during Execute. The
	// name karl was invoked under (when it matches a declared API) and the
	// KARL_API environment variable are the fallbacks; the flag takes
	// precedence.
	rootCmd.PersistentFlags().String("api", "", "name of the API to generate commands from, as declared in the configuration's apis list; overrides the KARL_API environment variable")
	// Complete --api values with the API names declared in the configuration.
	_ = rootCmd.RegisterFlagCompletionFunc("api", func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		return apiNameCompletions(cfg, toComplete), cobra.ShellCompDirectiveNoFileComp
	})

	// The log level is resolved from three sources, in order of precedence:
	// the --log-level flag, the KARL_LOG_LEVEL environment variable, and the
	// logLevel key in the configuration file. The flag is only known after
	// cobra parses the command line, so the resolution happens in
	// PersistentPreRunE, before any generated command runs.
	rootCmd.PersistentFlags().String("log-level", "", "log level: debug, info (default), warn, error; overrides the KARL_LOG_LEVEL environment variable and the logLevel configuration key")
	// Complete --log-level values with the supported level names.
	_ = rootCmd.RegisterFlagCompletionFunc("log-level", func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		return logLevelCompletions(toComplete), cobra.ShellCompDirectiveNoFileComp
	})

	// The --output-format flag chooses the format of the response body karl
	// writes to stdout: "json" writes the response body to stdout as-is so it
	// can be piped into other tools; "yaml" converts it to YAML. Diagnostics
	// go to stderr according to the log level. The flag is only known after
	// cobra parses the command line, so it is applied in PersistentPreRunE,
	// before any generated command runs.
	rootCmd.PersistentFlags().StringP("output-format", "F", httpclient.OutputYAML, "output format: json, yaml")
	// Complete --output-format values with the supported format names.
	_ = rootCmd.RegisterFlagCompletionFunc("output-format", func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		return outputFormatCompletions(toComplete), cobra.ShellCompDirectiveNoFileComp
	})

	rootCmd.PersistentPreRunE = func(cmd *cobra.Command, args []string) error {
		flagValue, _ := rootCmd.PersistentFlags().GetString("log-level")
		lvl, err := resolveLogLevel(flagValue, cfg.LogLevel)
		if err != nil {
			return err
		}
		logging.SetLevel(lvl)
		outputFormat, _ := rootCmd.PersistentFlags().GetString("output-format")
		if err := httpclient.SetOutputFormat(outputFormat); err != nil {
			return err
		}
		return nil
	}

	// Eagerly load spec and add subcommands so 'karl -h' lists available commands.
	apiName := resolveAPIName(preparseFlagValue(os.Args[1:], "api"), os.Args[0], cfg)
	addSpecCommands(rootCmd, cfg, apiName)

	rootCmd.AddCommand(&cobra.Command{
		Use:   "version",
		Short: "Print the karl version",
		Run: func(cmd *cobra.Command, args []string) {
			fmt.Printf("karl %s (commit %s, built %s)\n", version, commit, date)
		},
	})

	if err := rootCmd.Execute(); err != nil {
		os.Exit(1)
	}
}

// resolveLogLevel picks the effective log level from the three sources, in
// order of precedence: the --log-level flag value, the KARL_LOG_LEVEL
// environment variable, and the logLevel key from the configuration file. An
// empty flag value or environment variable counts as unset; an empty config
// value falls back to the default level.
func resolveLogLevel(flagValue, cfgLogLevel string) (logging.Level, error) {
	levelName := cfgLogLevel
	if v := strings.TrimSpace(os.Getenv(logging.EnvLogLevel)); v != "" {
		levelName = v
	}
	if v := strings.TrimSpace(flagValue); v != "" {
		levelName = v
	}
	if strings.TrimSpace(levelName) == "" {
		levelName = config.DefaultLogLevel
	}
	return logging.ParseLevel(levelName)
}

// resolveAPIName picks the name of the API to generate commands from. The
// sources are consulted in order of precedence: the --api flag value; the
// name karl was invoked under when it matches a declared API (karl can be
// symlinked or hardlinked to a name like an API name, e.g. palatine -> karl,
// and behaves as though --api palatine had been given); and the KARL_API
// environment variable. An empty result means no selection was requested, in
// which case the first declared API is used (or the spec discovered in the
// current directory).
func resolveAPIName(flagValue string, invoked string, cfg *config.Config) string {
	name := strings.TrimSpace(os.Getenv(config.EnvAPIName))
	if v := apiNameForInvokedName(invoked, cfg); v != "" {
		name = v
	}
	if v := strings.TrimSpace(flagValue); v != "" {
		name = v
	}
	return name
}

// apiNameForInvokedName returns the base name karl was invoked under when it
// matches the Name of one of the APIs declared in cfg: invoking karl through
// a symlink or hardlink named after a declared API behaves as though --api
// name had been given. It returns "" when invoked is empty, when no APIs are
// declared, or when no declared API carries that name. An unmatched invoked
// name is ignored, leaving the usual selection in place.
func apiNameForInvokedName(invoked string, cfg *config.Config) string {
	if cfg == nil || invoked == "" || len(cfg.APIs) == 0 {
		return ""
	}
	name := filepath.Base(invoked)
	for _, api := range cfg.APIs {
		if api.Name == name {
			return api.Name
		}
	}
	return ""
}

// preparseFlagValue scans the command-line arguments for the value of the
// long flag --name, accepting both the "--name value" and "--name=value"
// forms. It exists because the command tree is built from the selected API
// before cobra parses the command line, so --api must be readable from the
// raw arguments; cobra parses the flag again during Execute. Scanning stops
// at a "--" terminator, after which everything is positional. When the flag
// appears more than once, the last value wins, matching pflag.
func preparseFlagValue(args []string, name string) string {
	flag := "--" + name
	value := ""
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; {
		case arg == "--":
			return value
		case arg == flag:
			if i+1 < len(args) {
				value = args[i+1]
				i++
			}
		case strings.HasPrefix(arg, flag+"="):
			value = strings.TrimPrefix(arg, flag+"=")
		}
	}
	return value
}

// apiNameCompletions returns the names of the APIs declared in cfg that
// start with toComplete, for shell completion of the --api flag.
func apiNameCompletions(cfg *config.Config, toComplete string) []string {
	var names []string
	for _, api := range cfg.APIs {
		if strings.HasPrefix(api.Name, toComplete) {
			names = append(names, api.Name)
		}
	}
	return names
}

// logLevelCompletions returns the supported log level names that start with
// toComplete, for shell completion of the --log-level flag.
func logLevelCompletions(toComplete string) []string {
	var names []string
	for _, name := range logging.LevelNames() {
		if strings.HasPrefix(name, toComplete) {
			names = append(names, name)
		}
	}
	return names
}

// outputFormatCompletions returns the supported output format names that start
// with toComplete, for shell completion of the --output-format flag.
func outputFormatCompletions(toComplete string) []string {
	var names []string
	for _, name := range httpclient.OutputFormats() {
		if strings.HasPrefix(name, toComplete) {
			names = append(names, name)
		}
	}
	return names
}

// isShellCompletionRequest reports whether args (the arguments after the
// program name) is a cobra shell-completion request: while the user presses
// TAB, the shell runs "karl __complete <words...>" (or __completeNoDesc).
// Such requests must not be aborted by an unresolvable --api selection.
func isShellCompletionRequest(args []string) bool {
	return len(args) > 0 && (args[0] == cobra.ShellCompRequestCmd || args[0] == cobra.ShellCompNoDescRequestCmd)
}

// addSpecCommands loads the spec (if found) and attaches subcommands to cmd.
// When apiName names one of the APIs declared in the configuration, that
// API's spec is used; otherwise the first declared API is used, or the first
// spec file found in the current directory when the configuration declares
// none. An unknown apiName is a hard error, except during a shell-completion
// request, which falls back to the default API; other problems finding a spec
// are silent so 'karl -h' still works.
func addSpecCommands(cmd *cobra.Command, cfg *config.Config, apiName string) {
	specPath, api, err := resolveSpecPath(cfg, apiName)
	if err != nil && apiName != "" && isShellCompletionRequest(os.Args[1:]) {
		// A completion request must not be aborted by an unresolvable
		// selection: fall back to the default API so the shell can still
		// complete everything else.
		specPath, api, err = resolveSpecPath(cfg, "")
	}
	if err != nil {
		if apiName != "" {
			// An explicitly requested API could not be resolved: fail loudly
			// instead of silently generating no commands.
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		// No spec found: inject a hint into the help output
		cmd.Long = cmd.Long + "\n\nNote: run karl in a directory containing openapi.json/yaml or swagger.json/yaml, or declare APIs in the configuration file, to generate CLI commands."
		return // Show root help with no children
	}

	ctx := context.Background()
	doc, err := loadSpecDoc(ctx, specPath, api)
	if err != nil {
		return // Silently skip on load error so 'karl -h' still works
	}

	var opts commands.Options
	if api != nil {
		opts.BaseURL = api.BaseURL
		opts.Inject = api.Inject
	}

	subCommands, err := commands.CreateCommands(doc, opts)
	if err != nil {
		return
	}

	cmd.AddCommand(subCommands...)
}

// loadSpecDoc loads the API specification. When the configuration's spec field
// names an http/https URL, the specification is fetched over HTTP with the API's
// inject rules applied as request headers (see karl/internal/inject) and cached
// under the XDG cache directory for the API's CacheTTL (see
// karl/internal/cache): a fresh cached entry is reused instead of fetching
// again. Otherwise the specification is read from the filesystem path.
func loadSpecDoc(ctx context.Context, source string, api *config.API) (spec.SpecDoc, error) {
	if api != nil && config.IsRemoteSpec(source) {
		data, err := cache.Get(source, api.CacheTTL)
		if err != nil {
			logging.Warnf("failed to read the cached spec: %v", err)
		}
		if data == nil {
			headers, err := inject.Values(ctx, api.Inject)
			if err != nil {
				return nil, err
			}
			data, _, err = httpclient.FetchResource(source, headers, nil, inject.SensitiveHeaders(api.Inject))
			if err != nil {
				return nil, err
			}
			if err := cache.Put(source, data); err != nil {
				logging.Warnf("failed to cache the fetched spec: %v", err)
			}
		}
		return spec.ParseSpec(ctx, data)
	}
	return spec.LoadSpec(ctx, source)
}

func findSpecFile() (string, error) {
	for _, name := range specFiles {
		path := filepath.Join(".", name)
		if info, err := os.Stat(path); err == nil && !info.IsDir() {
			return path, nil
		}
	}
	sort.Strings(specFiles)
	return "", fmt.Errorf("no spec file found: expected one of %s in the current directory", strings.Join(specFiles, ", "))
}

// resolveSpecPath returns the path of the specification to generate commands
// from, together with the configuration entry of the selected API (nil when
// no API is declared and the spec is discovered in the current directory):
// the API named by apiName when one is given, so it overrides any spec file
// in the current directory; otherwise the first API declared in the
// configuration when there is one; otherwise the first spec file found in the
// current directory.
func resolveSpecPath(cfg *config.Config, apiName string) (string, *config.API, error) {
	if apiName != "" {
		api, err := cfg.LookupAPI(apiName)
		if err != nil {
			return "", nil, err
		}
		return api.Spec, api, nil
	}
	if len(cfg.APIs) > 0 {
		return cfg.APIs[0].Spec, &cfg.APIs[0], nil
	}
	specPath, err := findSpecFile()
	if err != nil {
		return "", nil, err
	}
	return specPath, nil, nil
}
