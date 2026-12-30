package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/mchlumsky/karl/internal/cache"
	"github.com/mchlumsky/karl/internal/commands"
	"github.com/mchlumsky/karl/internal/config"
	"github.com/mchlumsky/karl/internal/httpclient"
	"github.com/mchlumsky/karl/internal/inject"
	"github.com/mchlumsky/karl/internal/logging"
	"github.com/mchlumsky/karl/internal/spec"
)

// Version information, injected at build time via -ldflags (see .goreleaser.yaml).
var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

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
headers, verbose diagnostics, output formats, and environment variables.`,
		Example: `  # Query, header, and cookie parameters become prefixed flags
  karl get-pets --q-limit 10 --h-accept application/json --c-session abc123

  # Path parameters become positional arguments, ordered by appearance
  karl get-pet 42

  # Select an API declared in the configuration
  karl --api petstore get-pets

  # Override the base URL from the spec
  KARL_BASE_URL=https://staging.example.com karl get-pets

  # Pipe a request body in from stdin instead of the editor
  echo '{"title":"Dune"}' | karl create-book --stdin`,
		// Report failures as the error message alone; without this cobra would
		// dump the full usage block (every generated subcommand included)
		// after each error. The root flag also silences usage for subcommand
		// errors, since ExecuteC checks the root's SilenceUsage too.
		SilenceUsage: true,
		// The root command has no operation of its own; running karl without a
		// subcommand prints help. It is made runnable so that cobra runs the
		// PersistentPreRunE hook (which applies --verbose and validates
		// --output-format) for that invocation too: a non-runnable root returns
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
	httpclient.SetUserAgent("karl/" + version)

	// Resolve verbose mode before building the command tree so that
	// diagnostics emitted while the spec is loaded (e.g. a remote spec
	// fetch) respect the flag. PersistentPreRunE resolves it again once
	// cobra has parsed the command line.
	logging.SetVerbose(preparseBoolFlag(os.Args[1:], "verbose"))

	// The --api flag chooses which of the APIs declared in the configuration
	// generates the command tree. Its value must be known before the command
	// tree is built, so it is read from the raw command line arguments here;
	// cobra parses the flag again during Execute. The name karl was invoked
	// under (when it matches a declared API) and the KARL_API environment
	// variable are the fallbacks; the flag takes precedence.
	rootCmd.PersistentFlags().String("api", "", "name of the API to generate commands from, as declared in the configuration's apis list; overrides the KARL_API environment variable")
	// Complete --api values with the API names declared in the configuration.
	_ = rootCmd.RegisterFlagCompletionFunc("api", func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		return apiNameCompletions(cfg, toComplete), cobra.ShellCompDirectiveNoFileComp
	})

	// The --verbose flag controls whether karl writes diagnostics (the
	// request/response dump and non-fatal warnings) to stderr. It is only
	// known after cobra parses the command line, so it is applied in
	// PersistentPreRunE, before any generated command runs.
	rootCmd.PersistentFlags().Bool("verbose", false, "print diagnostics to stderr")

	// The --force flag skips karl's client-side validation of generated
	// commands: required parameters, enum membership, patterns, and numeric
	// bounds are all sent exactly as given. Generated commands read it from
	// their (inherited) flag set during RunE.
	rootCmd.PersistentFlags().Bool("force", false, "skip client-side validation of parameters (required, enum, pattern, range) and send the request as given")

	// The --dry-run flag prints the request karl would send (method, URL,
	// headers, query, cookies, path parameters) to stderr and exits without
	// sending it. Injected headers and editor-composed bodies are not part of
	// a dry run: those steps have side effects. --dry-run implies --verbose
	// so the dump is always shown.
	rootCmd.PersistentFlags().Bool("dry-run", false, "print the request that would be sent, without sending it")

	// The --stdin flag reads the request body from standard input instead of
	// opening $EDITOR, for POST, PUT, and PATCH operations: e.g.
	// echo '{"title":"Dune"}' | karl create-book --stdin. Generated commands
	// read it from their (inherited) flag set during RunE.
	rootCmd.PersistentFlags().Bool("stdin", false, "read the request body from stdin instead of opening $EDITOR (POST, PUT, PATCH)")

	// The --insecure flag skips TLS certificate verification, for APIs served
	// with a self-signed or internal certificate authority. It is applied
	// before the command tree is built, because a remote specification may be
	// fetched over HTTPS while the tree is built.
	httpclient.SetInsecure(preparseBoolFlag(os.Args[1:], "insecure"))
	rootCmd.PersistentFlags().Bool("insecure", false, "skip TLS certificate verification (insecure; for self-signed certificates)")

	// The --output-format flag chooses the format of the response body karl
	// writes to stdout: "json" writes the response body to stdout pretty-printed
	// so it can be piped into other tools; "yaml" converts it to YAML. Diagnostics
	// go to stderr only when --verbose is set. The flag is only known after
	// cobra parses the command line, so it is applied in PersistentPreRunE,
	// before any generated command runs.
	rootCmd.PersistentFlags().StringP("output-format", "F", httpclient.OutputYAML, "output format: json, yaml")
	// Complete --output-format values with the supported format names.
	_ = rootCmd.RegisterFlagCompletionFunc("output-format", func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		return outputFormatCompletions(toComplete), cobra.ShellCompDirectiveNoFileComp
	})

	rootCmd.PersistentPreRunE = func(cmd *cobra.Command, args []string) error {
		verbose, _ := rootCmd.PersistentFlags().GetBool("verbose")
		dryRun, _ := rootCmd.PersistentFlags().GetBool("dry-run")
		// --dry-run prints the request dump, which travels on the diagnostics
		// channel, so it implies --verbose.
		logging.SetVerbose(verbose || dryRun)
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

// resolveAPIName picks the name of the API to generate commands from. The
// sources are consulted in order of precedence: the --api flag value; the
// name karl was invoked under when it matches a declared API (karl can be
// symlinked or hardlinked to a name like an API name, e.g. acme -> karl,
// and behaves as though --api acme had been given); and the KARL_API
// environment variable. An empty result means no selection was requested, in
// which case the first declared API is used.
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

// preparseBoolFlag scans the command-line arguments for the boolean flag
// --name, accepting the "--name", "--name=true", and "--name=false" forms
// that cobra accepts. It exists for the same reason as preparseFlagValue:
// verbose mode must be resolved before the command tree is built. Scanning
// stops at a "--" terminator, after which everything is positional. When the
// flag appears more than once, the last occurrence wins, matching pflag.
func preparseBoolFlag(args []string, name string) bool {
	flag := "--" + name
	value := false
	for _, arg := range args {
		switch {
		case arg == "--":
			return value
		case arg == flag:
			value = true
		case strings.HasPrefix(arg, flag+"="):
			if v, err := strconv.ParseBool(strings.TrimPrefix(arg, flag+"=")); err == nil {
				value = v
			}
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

// addSpecCommands loads the spec and attaches subcommands to cmd. When
// apiName names one of the APIs declared in the configuration, that API's
// spec is used; otherwise the first declared API is used. An unknown apiName
// is a hard error, except during a shell-completion request, which falls
// back to the default API; when no API is declared, no subcommands are
// generated and a hint is injected into the help output, so 'karl -h' still
// works.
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
		// No API is declared: inject a hint into the help output
		cmd.Long = cmd.Long + "\n\nNote: declare APIs in the configuration file to generate CLI commands."
		return // Show root help with no children
	}

	ctx := context.Background()
	doc, err := loadSpecDoc(ctx, specPath, api)
	if err != nil {
		// Warn on stderr: stdout may be piped into other tools, stderr is
		// karl's diagnostic channel. Skipping the spec keeps 'karl -h' and
		// other invocations working.
		fmt.Fprintf(os.Stderr, "Warning: failed to load spec %q: %v\n", specPath, err)
		return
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
			logging.Printf("failed to read the cached spec: %v", err)
		}
		if data == nil {
			data, err = fetchRemoteSpec(ctx, source, api)
			if err != nil {
				return nil, err
			}
		}
		return spec.ParseSpec(ctx, data)
	}
	return spec.LoadSpec(ctx, source)
}

// fetchRemoteSpec fetches a remote specification over HTTP, making the request
// conditional when validators are cached for it: when the server answers
// 304 Not Modified, the cached copy is reused and its freshness refreshed so
// it is fresh for another TTL. The response's validators (ETag, Last-Modified)
// are stored next to the cached bytes so later fetches can be conditional.
func fetchRemoteSpec(ctx context.Context, source string, api *config.API) ([]byte, error) {
	headers, err := inject.Values(ctx, api.Inject)
	if err != nil {
		return nil, err
	}
	sensitive := inject.SensitiveHeaders(api.Inject)

	res, err := httpclient.FetchResourceConditional(source, headers, nil, sensitive, conditionalHeaders(source))
	if err != nil {
		return nil, err
	}
	if res.NotModified {
		// The server confirmed the cached copy is still current. Refresh its
		// freshness so it is reused for another TTL. When no cached copy
		// exists (e.g. the cache directory was cleared but a stale sidecar
		// remained), fall back to fetching it in full.
		if err := cache.Touch(source); err == nil {
			data, err := cache.Get(source, api.CacheTTL)
			if err == nil && data != nil {
				return data, nil
			}
		}
		logging.Printf("the server reported the spec is unmodified, but no cached copy is available; fetching it in full")
		res, err = httpclient.FetchResourceConditional(source, headers, nil, sensitive, nil)
		if err != nil {
			return nil, err
		}
	}
	if err := cache.PutWithMeta(source, res.Body, cache.Meta{ETag: res.ETag, LastModified: res.LastModified}); err != nil {
		logging.Printf("failed to cache the fetched spec: %v", err)
	}
	return res.Body, nil
}

// conditionalHeaders returns the HTTP conditional request headers for source,
// built from the validators cached for it (ETag → If-None-Match,
// Last-Modified → If-Modified-Since). It returns nil when no validators are
// cached, in which case the fetch is unconditional.
func conditionalHeaders(source string) map[string]string {
	meta, err := cache.GetMeta(source)
	if err != nil {
		logging.Printf("failed to read cached spec validators: %v", err)
		return nil
	}
	cond := make(map[string]string, 2)
	if meta.ETag != "" {
		cond["If-None-Match"] = meta.ETag
	}
	if meta.LastModified != "" {
		cond["If-Modified-Since"] = meta.LastModified
	}
	if len(cond) == 0 {
		return nil
	}
	return cond
}

// resolveSpecPath returns the path of the specification to generate commands
// from, together with the configuration entry of the selected API: the API
// named by apiName when one is given; otherwise the first API declared in
// the configuration. It returns an error when the named API does not exist
// or when no API is declared.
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
	return "", nil, fmt.Errorf("no APIs are declared in the configuration")
}
