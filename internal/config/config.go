// Package config loads karl's configuration file and validates it strictly.
//
// The configuration file has the shape:
//
//	apiVersion: karl/v1alpha1
//	kind: Config
//	httpTimeout: 30s
//	apis:
//	  - name: petstore
//	    spec: ./swagger.json
//	    baseURL: https://api.example.com/v1
//	    commandTemplate: "{{ kebab .OperationID }}"
//	    inject:
//	      - command: aws secretsmanager get-secret-value --secret-id prod --query SecretString --output text
//	        name: Authorization
//
// The apis list is optional. Each entry declares an API by name, points at
// its OpenAPI or Swagger specification with a filesystem path or an http/https
// URL: relative spec paths resolve against the directory of the configuration
// file being used, and absolute paths are used unchanged. A spec declared as an
// http or https URL is fetched over HTTP when karl generates commands, with the
// API's inject rules applied as request headers on that fetch; the fetched
// specification is cached under the XDG cache directory for the API's cacheTTL
// (a Go duration string such as 1h; default one hour; see
// karl/internal/cache).
//
// Each apis entry may also declare a baseURL that overrides the base URL the
// specification itself derives (servers for OpenAPI 3.x, host/basePath/schemes
// for Swagger 2.0). The KARL_BASE_URL environment variable takes precedence
// over it (see karl/internal/httpclient).
//
// Each apis entry may also declare a commandTemplate — a Go template for the
// command name karl generates for the API's operations — and a commands list of
// per-operation name overrides matched by operationId (see
// karl/internal/nametpl).
//
// Each apis entry may also declare an inject list: rules naming a command
// whose output karl uses as the value of a request header (e.g. a bearer
// token fetched from a credential helper). A rule's command is either a
// string (run through the shell: sh -c) or a list of arguments (executed
// directly, without a shell). A rule may declare sensitive: true to mask the
// header's value in karl's diagnostic output. Explicit --h-* flags take
// precedence over injected header values.
//
// Discovery order:
//
//  1. The file named by the KARL_CONFIG environment variable, when set and
//     non-empty (the analogue of KUBECONFIG). It takes precedence over both
//     the project-local and the user-global configuration files.
//  2. The project-local ./karl.yaml.
//  3. The user-global $XDG_CONFIG_HOME/karl/config.yaml, where an unset
//     XDG_CONFIG_HOME defaults to ~/.config per the XDG base directory
//     specification.
//
// When no file is found, Default applies.
//
// When the configuration declares APIs, the one to generate commands from is
// named by the --api command-line flag, or by the name karl was invoked
// under when it matches a declared API (karl can be symlinked or hardlinked
// to a name like an API name), or by the KARL_API environment variable, in
// that order of precedence; with none of them, the first entry is used.
package config

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/go-viper/mapstructure/v2"
	"github.com/spf13/viper"

	"github.com/mchlumsky/karl/internal/nametpl"
)

const (
	// EnvConfigFile names the environment variable that overrides the
	// configuration file location.
	EnvConfigFile = "KARL_CONFIG"

	// EnvAPIName names the environment variable that chooses which of the
	// APIs declared in the configuration generates the command tree. The
	// --api command-line flag takes precedence over it, and so does the name
	// karl was invoked under when it matches a declared API (see main).
	EnvAPIName = "KARL_API"

	// EnvXDGConfigHome names the environment variable that locates the user
	// configuration directory (see the XDG base directory specification).
	EnvXDGConfigHome = "XDG_CONFIG_HOME"

	// ProjectConfigFile is the project-local configuration file name, looked
	// up in the current working directory.
	ProjectConfigFile = "karl.yaml"

	// GlobalConfigDir is the directory, relative to the user configuration
	// directory, that holds the user-global configuration file.
	GlobalConfigDir = "karl"

	// GlobalConfigFile is the user-global configuration file name.
	GlobalConfigFile = "config.yaml"

	// SupportedAPIVersion is the only accepted apiVersion value.
	SupportedAPIVersion = "karl/v1alpha1"

	// SupportedKind is the only accepted kind value.
	SupportedKind = "Config"

	// DefaultHTTPTimeout bounds how long a single HTTP client operation may
	// take when the configuration file does not set httpTimeout.
	DefaultHTTPTimeout = 30 * time.Second

	// DefaultCacheTTL is how long a fetched remote specification is
	// considered fresh in the cache when the API entry does not set
	// cacheTTL: 3600 seconds (one hour).
	DefaultCacheTTL = 3600 * time.Second
)

// supportedFields lists the field names accepted in the configuration file,
// mirroring the mapstructure tags on Config. Viper lowercases every key it
// reads, so comparisons use the lowercased form. Fields nested inside the
// apis list are not enumerated here: viper reports only the top-level apis
// key, and the nested entry shape is enforced by mapstructure decoding.
var supportedFields = []string{"apiVersion", "kind", "httpTimeout", "apis"}

// Config is karl's validated configuration.
type Config struct {
	// APIVersion identifies the configuration schema version.
	APIVersion string `mapstructure:"apiVersion"`
	// Kind identifies the object kind.
	Kind string `mapstructure:"kind"`
	// HTTPTimeout is the timeout applied to HTTP client operations.
	HTTPTimeout time.Duration `mapstructure:"httpTimeout"`
	// APIs lists the APIs karl can generate commands from. It is optional;
	// when non-empty, the first entry is the one used (see main). Each
	// entry's Spec holds the resolved filesystem path of the API's
	// specification.
	APIs []API `mapstructure:"apis"`
}

// API declares one API karl can generate commands from.
type API struct {
	// Name identifies the API.
	Name string `mapstructure:"name"`
	// Spec is the filesystem path or the http/https URL of the API's
	// OpenAPI or Swagger specification. When the configuration file declares
	// a relative path, it is resolved against the directory holding the
	// configuration file. A URL spec is kept as declared and fetched over
	// HTTP when karl generates commands; the API's inject rules are applied
	// as request headers on that fetch, and the fetched specification is
	// cached under the XDG cache directory for the API's CacheTTL (default
	// one hour; see karl/internal/cache).
	Spec string `mapstructure:"spec"`
	// CacheTTL is how long the API's fetched remote specification is
	// considered fresh in the cache (see karl/internal/cache). It is
	// optional; when absent it defaults to DefaultCacheTTL (3600 seconds,
	// one hour). It is expressed as a Go duration string (e.g. 1h30m) and
	// only affects API specs declared as http/https URLs.
	CacheTTL time.Duration `mapstructure:"cacheTTL"`
	// BaseURL overrides the base URL the API's specification derives from
	// its servers (OpenAPI 3.x) or host/basePath/schemes (Swagger 2.0).
	// It is optional; when empty, the spec's own base URL is used. The
	// KARL_BASE_URL environment variable takes precedence over it.
	BaseURL string `mapstructure:"baseURL"`
	// Inject lists rules naming commands whose output karl uses as the
	// value of request headers sent to this API, e.g. a bearer token
	// fetched from a credential helper. It is optional; see InjectRule.
	Inject []InjectRule `mapstructure:"inject"`
	// CommandTemplate is the Go template rendered as the command name of
	// every operation of this API (see karl/internal/nametpl). It is
	// optional; when absent, names are derived from the operationId as
	// before. Templates see build-time data only: .APIName, .OperationID,
	// .Method, .Path, .Tags, and the parameter name lists.
	CommandTemplate string `mapstructure:"commandTemplate"`
	// Commands lists per-operation command name overrides, matched by exact
	// operationId. An override's Template wins over CommandTemplate for the
	// matching operation. It is optional; see CommandNameOverride.
	Commands []CommandNameOverride `mapstructure:"commands"`
}

// CommandNameOverride renames one operation: Template is the Go template
// rendered as the command name for the operation whose operationId matches.
// Overrides live under the optional per-API commands list.
type CommandNameOverride struct {
	// OperationID is the operation to rename, matched exactly against the
	// spec's operationId.
	OperationID string `mapstructure:"operationId"`
	// Template is the Go template rendered as the operation's command name
	// (see karl/internal/nametpl).
	Template string `mapstructure:"template"`
}

// CommandOverrideMap returns the API's per-operation command name overrides,
// keyed by operationId.
func (a *API) CommandOverrideMap() map[string]string {
	m := make(map[string]string, len(a.Commands))
	for _, o := range a.Commands {
		m[o.OperationID] = o.Template
	}
	return m
}

// InjectRule declares a command karl runs before sending requests to an API,
// whose output becomes the value of a request header (e.g. a bearer token).
// Rules live under the optional per-API inject list.
type InjectRule struct {
	// Command is the command to run, normalized at load time: a YAML
	// string becomes a shell invocation ({"sh", "-c", s}) so pipes,
	// redirections, and environment-variable expansion work; a YAML list is
	// used as the argv as-is, without a shell.
	Command []string `mapstructure:"command"`
	// Into names the part of the request the command output is injected
	// into. It defaults to "header"; "query" is also supported. "path"
	// is recognized but rejected as not yet supported.
	Into string `mapstructure:"into"`
	// Name is the name of the request part (header or query parameter) the
	// command output becomes the value of.
	Name string `mapstructure:"name"`
	// Sensitive marks the rule's header as sensitive: when true, the
	// header's value is masked in karl's diagnostic output (e.g. the
	// --verbose request dump). It is optional; false or absent leaves the
	// value unmasked.
	Sensitive bool `mapstructure:"sensitive"`
}

// shellCommandHook normalizes the inject command field's string form: a YAML
// scalar becomes the argv of a shell invocation ({"sh", "-c", s}), while the
// list form decodes unchanged. It is applied to every string-to-[]string
// conversion; the inject command field is currently the only one.
func shellCommandHook(f reflect.Type, t reflect.Type, data any) (any, error) {
	sliceType := reflect.TypeFor[[]string]()
	if f != reflect.TypeFor[string]() || t != sliceType {
		return data, nil
	}
	s, ok := data.(string)
	if !ok || strings.TrimSpace(s) == "" {
		// An empty string form means "no command"; validation reports it.
		return []string(nil), nil
	}
	return []string{"sh", "-c", s}, nil
}

// LookupAPI returns the entry in the APIs list whose Name matches name.
// Matching is exact. It returns an error when no entry declares that name,
// listing the available names in declaration order.
func (c *Config) LookupAPI(name string) (*API, error) {
	for i := range c.APIs {
		if c.APIs[i].Name == name {
			return &c.APIs[i], nil
		}
	}
	if len(c.APIs) == 0 {
		return nil, fmt.Errorf("no APIs are declared in the configuration, cannot select %q", name)
	}
	names := make([]string, len(c.APIs))
	for i := range c.APIs {
		names[i] = c.APIs[i].Name
	}
	return nil, fmt.Errorf("no API named %q is declared in the configuration (available APIs: %s)", name, strings.Join(names, ", "))
}

// Default returns the configuration applied when no configuration file is
// found.
func Default() *Config {
	return &Config{
		APIVersion:  SupportedAPIVersion,
		Kind:        SupportedKind,
		HTTPTimeout: DefaultHTTPTimeout,
	}
}

// Load discovers the configuration file and loads it, returning Default when
// no file is found. An error is returned when the discovered file cannot be
// read, parsed, or validated.
func Load() (*Config, error) {
	path, err := DiscoverPath()
	if err != nil {
		return nil, err
	}
	if path == "" {
		return Default(), nil
	}
	return LoadFile(path)
}

// DiscoverPath returns the path of the configuration file to use, or the empty
// string when no configuration file exists. The KARL_CONFIG environment
// variable takes precedence over the project-local and the user-global
// configuration files; unlike those, a KARL_CONFIG pointing at a missing file
// is an error rather than a silent fallthrough.
func DiscoverPath() (string, error) {
	if p := strings.TrimSpace(os.Getenv(EnvConfigFile)); p != "" {
		if _, err := os.Stat(p); err != nil {
			return "", fmt.Errorf("configuration file specified by %s does not exist: %s", EnvConfigFile, p)
		}
		return p, nil
	}
	if isFile(ProjectConfigFile) {
		return ProjectConfigFile, nil
	}
	if global := globalConfigPath(); global != "" && isFile(global) {
		return global, nil
	}
	return "", nil
}

// LoadFile reads, parses, and strictly validates the configuration file at
// path. Unknown fields, a missing or unknown apiVersion or kind, a malformed
// httpTimeout, and malformed apis entries are rejected.
// Relative api spec paths are resolved against the directory holding path.
func LoadFile(path string) (*Config, error) {
	v := viper.New()
	v.SetConfigFile(path)
	if err := v.ReadInConfig(); err != nil {
		return nil, fmt.Errorf("failed to read configuration file %s: %w", path, err)
	}

	if err := checkUnknownFields(v, path); err != nil {
		return nil, err
	}

	cfg := &Config{}
	if err := v.UnmarshalExact(cfg, viper.DecodeHook(mapstructure.ComposeDecodeHookFunc(
		shellCommandHook,
		mapstructure.StringToSliceHookFunc(","),
		mapstructure.StringToTimeDurationHookFunc(),
	))); err != nil {
		return nil, fmt.Errorf("invalid configuration in %s: %w", path, err)
	}

	if err := validate(cfg, v, path); err != nil {
		return nil, err
	}
	return cfg, nil
}

// validate enforces the semantic constraints that struct decoding cannot
// express: the accepted apiVersion and kind values, the httpTimeout duration,
// and the apis entries. It also applies the default for httpTimeout when the
// key is absent.
func validate(cfg *Config, v *viper.Viper, path string) error {
	switch {
	case strings.TrimSpace(cfg.APIVersion) == "":
		return fmt.Errorf("configuration in %s is missing apiVersion (expected %q)", path, SupportedAPIVersion)
	case cfg.APIVersion != SupportedAPIVersion:
		return fmt.Errorf("unsupported apiVersion %q in %s (supported: %q)", cfg.APIVersion, path, SupportedAPIVersion)
	}

	switch {
	case strings.TrimSpace(cfg.Kind) == "":
		return fmt.Errorf("configuration in %s is missing kind (expected %q)", path, SupportedKind)
	case cfg.Kind != SupportedKind:
		return fmt.Errorf("unsupported kind %q in %s (supported: %q)", cfg.Kind, path, SupportedKind)
	}

	if v.IsSet("httpTimeout") {
		raw, ok := v.Get("httpTimeout").(string)
		if !ok {
			return fmt.Errorf("httpTimeout in %s must be a duration string such as %q", path, DefaultHTTPTimeout)
		}
		d, err := time.ParseDuration(strings.TrimSpace(raw))
		if err != nil {
			return fmt.Errorf("invalid httpTimeout %q in %s: %w", raw, path, err)
		}
		if d < 0 {
			return fmt.Errorf("httpTimeout in %s must not be negative", path)
		}
		cfg.HTTPTimeout = d
	} else {
		cfg.HTTPTimeout = DefaultHTTPTimeout
	}

	if err := validateAPIs(cfg, v, path); err != nil {
		return err
	}
	return nil
}

// validateAPIs enforces the constraints on the optional apis list: every entry
// must declare a non-empty name and a spec. A spec is either a filesystem path
// (relative paths are resolved against the directory holding the configuration
// file and must name an existing file) or an http/https URL, which is kept as
// declared and fetched over HTTP when karl generates commands. Any other URL
// scheme is rejected. A declared cacheTTL must be a non-negative duration
// string; an absent one defaults to DefaultCacheTTL. A declared baseURL is
// validated as an absolute URL; an absent one simply means no override. Each
// entry's inject list is validated by validateInjectRules.
func validateAPIs(cfg *Config, v *viper.Viper, path string) error {
	dir := filepath.Dir(path)
	for i := range cfg.APIs {
		api := &cfg.APIs[i]
		if strings.TrimSpace(api.Name) == "" {
			return fmt.Errorf("apis[%d] in %s is missing name", i, path)
		}
		spec := strings.TrimSpace(api.Spec)
		switch {
		case spec == "":
			return fmt.Errorf("apis[%d] (%s) in %s is missing spec", i, api.Name, path)
		case IsRemoteSpec(spec):
			// An http/https URL: kept as declared; the specification is
			// fetched over HTTP when karl generates commands (see main and
			// karl/internal/httpclient).
		case strings.Contains(spec, "://"):
			return fmt.Errorf("apis[%d] (%s) in %s declares spec %q: remote specs must be http or https URLs", i, api.Name, path, spec)
		default:
			if !filepath.IsAbs(spec) {
				spec = filepath.Join(dir, spec)
			}
			if !isFile(spec) {
				return fmt.Errorf("apis[%d] (%s) in %s declares spec %s, which does not exist", i, api.Name, path, spec)
			}
		}
		api.Spec = spec

		// cacheTTL bounds how long the API's fetched remote specification
		// stays fresh in the cache. Validate the raw value the way
		// httpTimeout is validated: it must be a duration string, never a
		// bare number (which mapstructure would silently read as
		// nanoseconds).
		ttlKey := fmt.Sprintf("apis.%d.cachettl", i)
		if v.IsSet(ttlKey) {
			raw, ok := v.Get(ttlKey).(string)
			if !ok {
				return fmt.Errorf("apis[%d] (%s) in %s must declare cacheTTL as a duration string such as %q", i, api.Name, path, DefaultCacheTTL)
			}
			d, err := time.ParseDuration(strings.TrimSpace(raw))
			if err != nil {
				return fmt.Errorf("invalid cacheTTL %q in apis[%d] (%s) of %s: %w", raw, i, api.Name, path, err)
			}
			if d < 0 {
				return fmt.Errorf("cacheTTL in apis[%d] (%s) of %s must not be negative", i, api.Name, path)
			}
			api.CacheTTL = d
		} else {
			api.CacheTTL = DefaultCacheTTL
		}

		baseURL, err := validateBaseURL(api.BaseURL)
		if err != nil {
			return fmt.Errorf("apis[%d] (%s) in %s: %w", i, api.Name, path, err)
		}
		api.BaseURL = baseURL

		if err := validateCommandTemplates(api, i, path); err != nil {
			return err
		}

		if err := validateInjectRules(api, i, path); err != nil {
			return err
		}
	}
	return nil
}

// IsRemoteSpec reports whether spec names a remote specification: an http or
// https URL with a host. Only these schemes are accepted for the spec field of
// an API entry; karl fetches such a specification over HTTP when it generates
// commands, applying the API's inject rules as request headers on the fetch.
func IsRemoteSpec(spec string) bool {
	u, err := url.Parse(strings.TrimSpace(spec))
	return err == nil && u.Host != "" && (u.Scheme == "http" || u.Scheme == "https")
}

// validateCommandTemplates enforces the constraints on an API's command name
// templates: a declared commandTemplate must parse as a Go template and must
// not be whitespace-only, and every commands entry must declare a non-empty
// operationId and a non-empty, parseable template.
func validateCommandTemplates(api *API, index int, path string) error {
	if api.CommandTemplate != "" && strings.TrimSpace(api.CommandTemplate) == "" {
		return fmt.Errorf("apis[%d] (%s) in %s declares commandTemplate that is empty or whitespace-only", index, api.Name, path)
	}
	if strings.TrimSpace(api.CommandTemplate) != "" {
		if _, err := nametpl.Parse(api.CommandTemplate); err != nil {
			return fmt.Errorf("apis[%d] (%s) in %s declares invalid commandTemplate: %w", index, api.Name, path, err)
		}
	}

	for j := range api.Commands {
		o := &api.Commands[j]
		where := fmt.Sprintf("apis[%d] (%s) in %s commands[%d]", index, api.Name, path, j)
		if strings.TrimSpace(o.OperationID) == "" {
			return fmt.Errorf("%s is missing operationId", where)
		}
		if strings.TrimSpace(o.Template) == "" {
			return fmt.Errorf("%s is missing template", where)
		}
		if _, err := nametpl.Parse(o.Template); err != nil {
			return fmt.Errorf("%s declares invalid template: %w", where, err)
		}
		o.OperationID = strings.TrimSpace(o.OperationID)
		o.Template = strings.TrimSpace(o.Template)
	}
	return nil
}

// validateInjectRules enforces the constraints on an API's optional inject
// list: every rule must declare a command and a header name; the into target
// must be supported (only "header" so far). into defaults to "header" when
// absent.
func validateInjectRules(api *API, index int, path string) error {
	for j := range api.Inject {
		rule := &api.Inject[j]
		where := fmt.Sprintf("apis[%d] (%s) in %s inject[%d]", index, api.Name, path, j)

		if len(rule.Command) == 0 {
			return fmt.Errorf("%s is missing command", where)
		}

		into := strings.ToLower(strings.TrimSpace(rule.Into))
		if into == "" {
			into = "header"
		}
		switch into {
		case "header", "query":
		default:
			return fmt.Errorf("%s declares unsupported into %q (supported: header, query)", where, into)
		}
		rule.Into = into

		name := strings.TrimSpace(rule.Name)
		if name == "" {
			return fmt.Errorf("%s is missing name", where)
		}
		if strings.ContainsAny(name, " \t\r\n") {
			return fmt.Errorf("%s declares invalid name %q: a header or query name must not contain whitespace", where, name)
		}
		rule.Name = name
	}
	return nil
}

// validateBaseURL checks that a declared baseURL is a usable absolute URL and
// returns it trimmed of surrounding whitespace. An empty value is allowed (it
// means the API declares no override, so the spec's own base URL applies). A
// value without a scheme is treated as http://, matching the normalization
// applied to the KARL_BASE_URL environment variable.
func validateBaseURL(raw string) (string, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return "", nil
	}
	candidate := v
	if !strings.Contains(candidate, "://") {
		candidate = "http://" + candidate
	}
	u, err := url.Parse(candidate)
	if err != nil {
		return "", fmt.Errorf("declares invalid baseURL %q: %w", raw, err)
	}
	if u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("declares invalid baseURL %q: expected an absolute URL such as https://api.example.com", raw)
	}
	return candidate, nil
}

// isSupportedField reports whether key names a field accepted in the
// configuration file, ignoring case.
func isSupportedField(key string) bool {
	key = strings.ToLower(key)
	for _, name := range supportedFields {
		if strings.ToLower(name) == key {
			return true
		}
	}
	return false
}

// checkUnknownFields rejects configuration files that declare fields the
// Config struct does not know about. Viper lowercases every key it reads, so
// unknown fields are reported with their lowercased name.
func checkUnknownFields(v *viper.Viper, path string) error {
	var unknown []string
	for _, key := range v.AllKeys() {
		if !isSupportedField(key) {
			unknown = append(unknown, key)
		}
	}
	if len(unknown) == 0 {
		return nil
	}

	sort.Strings(unknown)
	quoted := make([]string, len(unknown))
	for i, key := range unknown {
		quoted[i] = fmt.Sprintf("%q", key)
	}
	noun := "field"
	if len(unknown) > 1 {
		noun = "fields"
	}
	return fmt.Errorf("unknown %s %s in %s (supported fields: %s)",
		noun, strings.Join(quoted, ", "), path, strings.Join(supportedFields, ", "))
}

// globalConfigPath returns the path of the user-global configuration file, or
// the empty string when the user's home directory cannot be determined. An
// unset XDG_CONFIG_HOME defaults to ~/.config per the XDG base directory
// specification.
func globalConfigPath() string {
	dir := strings.TrimSpace(os.Getenv(EnvXDGConfigHome))
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		dir = filepath.Join(home, ".config")
	}
	return filepath.Join(dir, GlobalConfigDir, GlobalConfigFile)
}

// isFile reports whether path names an existing regular file.
func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}
