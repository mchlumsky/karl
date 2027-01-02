# karl

karl is a command-line client whose commands are generated dynamically at runtime
from an OpenAPI or Swagger specification. There is no code generation step, no
client library to maintain, and nothing to keep in sync with the API. Declare
your APIs in the configuration file and one subcommand per API operation
appears.

![karl demo](demo/demo.gif)

## Contents

- [Installation](#installation)
- [Getting started](#getting-started)
- [Configuration](#configuration)
- [Multiple APIs](#multiple-apis)
- [Base URL](#base-url)
- [Making requests](#making-requests)
- [Environment variables](#environment-variables)
- [Shell completion](#shell-completion)
- [Command name templates](#command-name-templates)
- [How it works](#how-it-works)
- [Generated commands](#generated-commands)

## Installation

### Homebrew

karl is published as a Homebrew cask in the [`mchlumsky/homebrew-tap`](https://github.com/mchlumsky/homebrew-tap) tap:

```sh
brew install mchlumsky/tap/karl
```

Or add the tap once and install from it:

```sh
brew tap mchlumsky/tap
brew install karl
```

The cask installs shell completions for bash, zsh, and fish alongside the binary.

### DEB and RPM packages

karl is published as `.deb` and `.rpm` packages (built with
[GoReleaser](https://goreleaser.com) and compressed with UPX) to a public
[Fury.io](https://fury.io) repository and to
[GitHub Releases](https://github.com/mchlumsky/karl/releases).

**Debian and Ubuntu (APT)** — add the Fury repository and install. The
repository is public and unsigned, so `trusted=yes` is required:

```sh
echo "deb [trusted=yes] https://apt.fury.io/mchlumsky/ /" | sudo tee /etc/apt/sources.list.d/mchlumsky.list
sudo apt update
sudo apt install karl
```

**Fedora, RHEL, and other RPM systems (DNF/YUM)** — create a repository file
and install:

```sh
sudo tee /etc/yum.repos.d/mchlumsky.repo <<'EOF'
[mchlumsky]
name=mchlumsky
baseurl=https://yum.fury.io/mchlumsky/
enabled=1
gpgcheck=0
EOF
sudo dnf install karl
```

Packages are available for `amd64`/`x86_64` and `arm64`/`aarch64`. Both install
shell completions for bash, zsh, and fish alongside the binary.

Alternatively, download the package for your architecture directly from
[GitHub Releases](https://github.com/mchlumsky/karl/releases) and install it
with `sudo apt install ./karl_<version>_<arch>.deb` or `sudo dnf install
./karl-<version>-1.<arch>.rpm`.

### Go install

With [Go](https://go.dev) 1.27 or newer installed:

```sh
go install github.com/mchlumsky/karl@latest
```

The `karl` binary is placed in `$(go env GOPATH)/bin` (usually `~/go/bin`);
make sure that directory is on your `PATH`.

## Getting started

Create a `karl.yaml` declaring the APIs you want. A `spec` can be a local
file (resolved relative to the configuration file) or an `http`/`https` URL:

```yaml
apiVersion: karl/v1alpha1
kind: Config
apis:
  - name: petstore            # local spec
    spec: ./openapi.json
  - name: pokeapi             # remote spec, fetched and cached over HTTPS
    spec: https://raw.githubusercontent.com/PokeAPI/pokeapi/refs/heads/master/openapi.yml
```

One subcommand per operation appears, named after the operation's
`operationId`:

```sh
karl --api petstore list-pets
karl --api pokeapi pokemon_list
```

See [Configuration](#configuration) for optional fields such as `baseURL`,
`cacheTTL`, and `inject`.

## Configuration

The configuration file is discovered in this order:

1. The file named by the `KARL_CONFIG` environment variable (when set)
2. The project-local `./karl.yaml`
3. The user-global `$XDG_CONFIG_HOME/karl/config.yaml` (defaults to
   `~/.config/karl/config.yaml`)

The configuration must declare `apiVersion` (`karl/v1alpha1`) and `kind`
(`Config`). Unknown fields are rejected:

```yaml
apiVersion: karl/v1alpha1
kind: Config
httpTimeout: 30s        # timeout for HTTP client operations (optional, default 30s)
apis:                   # optional list of APIs
  - name: petstore
    spec: ./openapi.yaml
    baseURL: https://api.example.com/v1
    cacheTTL: 1h         # how long a fetched remote spec stays cached (optional, default 3600s)
    commandTemplate: "{{ kebab .OperationID }}"   # Go template for command names (optional)
    inject:
      - command: aws secretsmanager get-secret-value --secret-id prod --query SecretString --output text
        into: header
        name: Authorization
        sensitive: true
```

### Options

| Field                       | Type                      | Default          | Meaning                                                                                                                                                                                                                                                                                                                                                                                                                     |
|-----------------------------|---------------------------|------------------|-------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|
| `apiVersion`                | string                    | — (required)     | Must be `karl/v1alpha1`.                                                                                                                                                                                                                                                                                                                                                                                                      |
| `kind`                      | string                    | — (required)     | Must be `Config`.                                                                                                                                                                                                                                                                                                                                                                                                             |
| `httpTimeout`               | Go duration string        | `30s`            | Bounds how long a single HTTP request may take.                                                                                                                                                                                                                                                                                                                                                                              |
| `apis`                      | list of objects           | —                | Optional list of APIs; each entry declares one API (fields below).                                                                                                                                                                                                                                                                                                                                                          |
| `apis[].name`               | string                    | — (required)     | The API's name; used by `--api`, `KARL_API`, and command-name selection (see Multiple APIs).                                                                                                                                                                                                                                                                                                                                 |
| `apis[].spec`               | string (path or URL)      | — (required)     | The API's specification: a filesystem path (relative paths resolve against the configuration file's directory) or an `http`/`https` URL. Remote specs are fetched with the API's `inject` rules applied as request headers, then cached (see `cacheTTL`).                                                                                                                                                    |
| `apis[].baseURL`            | string (URL)              | from the spec    | Overrides the base URL derived from the spec (see Base URL).                                                                                                                                                                                                                                                                                                                                                                 |
| `apis[].cacheTTL`           | Go duration string        | `3600s`          | How long a fetched remote spec stays cached (e.g. `1h30m`), stored under `$XDG_CACHE_HOME/karl` (default `~/.cache/karl`). While fresh, no fetch occurs; when stale, karl revalidates with the stored `ETag`/`Last-Modified` validators, and a `304 Not Modified` reuses the cached copy without transferring the body again.                                                             |
| `apis[].inject`             | list of objects           | —                | Optional list of rules whose command output becomes the value of a request header or query parameter (e.g. a bearer token from a credential helper). Explicit `--h-*`/`--q-*` flags win over injected values. Commands time out after 30 seconds.                                                                                                                                                            |
| `apis[].inject[].command`   | string or list of strings | — (required)     | The command producing the value. Declared as a YAML string it runs through the shell (`sh -c`); declared as a list of arguments it runs without a shell.                                                                                                                                                                                                                                                                         |
| `apis[].inject[].into`      | string                    | `header`         | Which part of the request receives the value: `header` or `query` (`path` is recognized but rejected).                                                                                                                                                                                                                                                                                                                       |
| `apis[].inject[].name`      | string                    | — (required)     | The header or query parameter's name.                                                                                                                                                                                                                                                                                                                                                                                        |
| `apis[].inject[].sensitive` | boolean                   | `false`          | When `true`, masks the value in karl's diagnostic output (e.g. `--verbose` request logs).                                                                                                                                                                                                                                                                                                                                    |
| `apis[].commandTemplate`   | Go template string        | from the spec    | Template for the command name karl generates for every operation of this API (see [Command name templates](#command-name-templates)).                                                                                                                                                                                                                                                                                      |
| `apis[].commands`          | list of objects           | —                | Optional list of per-operation command name overrides, matched by `operationId` (see [Command name templates](#command-name-templates)).                                                                                                                                                                                                                                                                                    |
| `apis[].commands[].operationId` | string               | — (required)     | The operation to rename, matched exactly against the spec's `operationId`.                                                                                                                                                                                                                                                                                                                                                  |
| `apis[].commands[].template`   | Go template string    | — (required)     | Template for the operation's command name; wins over `apis[].commandTemplate` for the matching operation.                                                                                                                                                                                                                                                                                                                     |

## Multiple APIs

When the configuration declares `apis`, karl can generate the command tree for
any of them. The API to use is resolved in this order:

1. The `--api` flag: `karl --api petstore get-pets`
2. The name karl was invoked under, when it matches a declared API name (see
   below)
3. The `KARL_API` environment variable
4. With none of the above, the first entry in the `apis` list

An `--api` value or `KARL_API` value that matches no declared API is an error.

### Selecting an API by command name

Because karl reads the name it was invoked under, you can symlink or hardlink it
to the name of a declared API and have that API selected automatically:

```sh
ln -s "$(command -v karl)" ~/.local/bin/petstore-staging
ln -s "$(command -v karl)" ~/.local/bin/petstore-prod

petstore-staging list-pets   # same as: karl --api petstore-staging list-pets
petstore-prod list-pets      # same as: karl --api petstore-prod list-pets
```

Symlinks and hardlinks behave identically; only the invoked name matters. If
the name you invoked karl under does not match any declared API, karl falls back
to its normal behavior (the resolution order above). An explicit `--api` flag
always wins, regardless of the name of the link.

This pairs especially well with per-environment credentials via `inject`: one
link per environment, each pulling its token from a different credential
helper, with nothing to remember at the command line.

## Base URL

The base URL is taken from the spec (`servers` for OpenAPI 3.x,
`host`/`basePath`/`schemes` for Swagger 2.0). Two things can override it, in
order of precedence:

1. The `KARL_BASE_URL` environment variable
2. The API's `baseURL` field in the configuration file (see above)

## Making requests

How karl builds and sends a request depends on the method and the flags you
passed:

```mermaid
flowchart TD
    A[karl subcommand] --> B{"--dry-run?"}
    B -- yes --> C["print method, URL, headers,<br/>query, cookies, path params<br/>to stderr and exit"]
    B -- no --> D{"body needed?"}
    D -- no --> G
    D -- POST --> E["open $EDITOR pre-populated<br/>with an example body"]
    D -- "PUT / PATCH" --> F["GET current resource,<br/>open it in $EDITOR"]
    D -- "--stdin" --> H[read body from stdin]
    E -- saved --> G
    E -- "unsaved (e.g. :q!)" --> X[cancel, nothing sent]
    F -- saved --> G
    F -- "unsaved" --> X
    F -- "GET failed" --> F2["editor pre-populated<br/>with a spec example, if any"]
    F2 --> E
    H --> G
    G["convert body to the media type<br/>declared in the spec"] --> I[send the request]
    I --> J{response}
    J -- "2xx / 3xx" --> K[exit 0]
    J -- "4xx / 5xx" --> L["exit non-zero, error includes<br/>the response body, truncated to 512 bytes"]
```

### Request bodies

- **GET, HEAD, DELETE, OPTIONS, TRACE** take no body and are sent as-is.
- **POST** opens `$EDITOR` (falling back to `vi`) pre-populated with an example
  request body: the spec's declared example if present, otherwise one generated
  from the body schema. Saving and exiting sends the file as the body; exiting
  without saving (e.g. vim's `:q!`) cancels the operation.
- **PUT** and **PATCH** first fetch the current representation with a GET
  request and open it in `$EDITOR`. If the GET fails, the editor is
  pre-populated with a spec example when one is declared. Unsaved exit cancels.
- **`--stdin`** reads the body from standard input instead of the editor, for
  POST, PUT, and PATCH. Piped bytes are interpreted as YAML (JSON counts) and
  converted to the media type the spec declares (JSON if none is declared).
  Empty stdin is an error, and `--stdin` is rejected on methods that take no
  body.
- **Non-standard methods** (e.g. WebDAV's `PROPFIND`) are printed as a dry run.

YAML and JSON bodies are presented in the editor as YAML and converted back to
the declared media type before sending. Bodies with any other media type (e.g.
`application/xml`) are sent verbatim: the bytes saved in the editor (or piped
in) are sent unchanged with the spec's `Content-Type`.

```sh
echo '{"title":"Dune","author":"Frank Herbert"}' | karl create-book --stdin
```
## Environment variables

| Variable          | Purpose                                                        |
|-------------------|----------------------------------------------------------------|
| `KARL_CONFIG`     | path to the configuration file to use                          |
| `KARL_API`        | name of the API to generate commands from                      |
| `KARL_BASE_URL`   | overrides the base URL derived from the spec and the config     |
| `EDITOR`          | editor used to compose request bodies (falls back to `vi`)      |
| `NO_COLOR`        | when set to a non-empty value, disables colorized output         |
| `CLICOLOR_FORCE`  | when set to a non-empty value, forces colorized output even when piped |
| `XDG_CONFIG_HOME` | locates the user-global configuration directory                 |
| `XDG_CACHE_HOME`  | locates the user cache directory (cached remote specs)          |
| `HTTP_PROXY`       | proxy used for `http://` requests (standard Go variable)         |
| `HTTPS_PROXY`      | proxy used for `https://` requests (standard Go variable)         |
| `NO_PROXY`         | comma-separated hosts that bypass the proxy                       |

## Shell completion

karl provides shell completion for subcommands, flags, and flag values (`--api`
is completed from the configuration, and `--output-format` from the supported
format names):

```sh
karl completion bash > /etc/bash_completion.d/karl
karl completion zsh > "${fpath[1]}/_karl"
karl completion fish > ~/.config/fish/completions/karl.fish
```

Static completion scripts for bash, zsh, and fish also live in
[`completions/`](./completions).

## Command name templates

By default, each operation's command name is derived from its `operationId`
(kebab-cased). The configuration can override this with Go templates: an
API-wide `commandTemplate` applies to every operation of that API, and a
per-operation `commands` list (matched by `operationId`) wins over it.

```yaml
apiVersion: karl/v1alpha1
kind: Config
apis:
  - name: petstore
    spec: ./openapi.yaml
    commandTemplate: "{{ kebab .OperationID }}"
    commands:
      - operationId: healthCheck
        template: "status"
```

```sh
karl --api petstore get-pet-by-id    # from "{{ kebab .OperationID }}"
karl --api petstore status           # from the per-operation override
```

Templates execute against build-time data only — cobra resolves a command by
name before it parses flags and arguments, so runtime values cannot influence
a command name:

| Variable            | Example value   | Meaning                                        |
|---------------------|-----------------|------------------------------------------------|
| `.APIName`          | `petstore`      | The API's declared name.                       |
| `.OperationID`      | `getPetById`    | The operationId as declared (empty if none).   |
| `.Method`           | `GET`           | The operation's HTTP method, uppercased.       |
| `.Path`             | `/pets/{petId}` | The path template, as declared.                |
| `.Tags`             | `pet`, `store`  | The operation's tags, in order.                |
| `.PathParams`       | `petId`         | Path parameter names, ordered by appearance.   |
| `.QueryParams`      | `limit`         | Query parameter names, in order.               |
| `.HeaderParams`     | `X-Api-Key`     | Header parameter names, in order.              |
| `.CookieParams`     | `session`       | Cookie parameter names, in order.              |

Helper functions: `kebab` (camelCase → kebab-case), `lower`, `upper`, and
`join` (e.g. `{{ join .Tags "-" }}`).

Templates are validated when the configuration loads: a template that does not
parse, a whitespace-only template, or a `commands` entry missing its
`operationId` or `template` is a hard error. A template that renders to an
empty name, or to a name containing whitespace, is also an error at command
generation time, because cobra takes the first word of a command's use line
as its name. Rendered names that collide between operations get numeric
suffixes (`-2`, `-3`, ...) exactly as the default names do.

An override whose `operationId` matches no operation in the spec is simply
never applied.

## How it works

Specs come from the APIs declared in the configuration file (see Configuration
above): karl generates commands for the API selected by the `--api` flag, the
name karl was invoked under, or the `KARL_API` environment variable,
defaulting to the first declared API. Each API's `spec` is a filesystem path
or an `http`/`https` URL.

Both OpenAPI 3.x and Swagger 2.0 are supported. The spec is parsed and a cobra
command tree is built from it: one subcommand per operation, named after the
operation's `operationId` in kebab-case (falling back to method + path when
there is none).

```mermaid
flowchart LR
    subgraph selection["API selection"]
        A["--api flag"] --> S
        B["name karl was invoked under"] --> S
        C["KARL_API env var"] --> S
        D["first declared API<br/>(default)"] --> S
    end
    S["selected API's spec"] --> P{"path or URL?"}
    P -- filesystem --> R[read spec file]
    P -- "http(s)" --> F[fetch spec]
    R & F --> X["parse spec<br/>(OpenAPI 3.x or Swagger 2.0)"]
    X --> T["build cobra command tree:<br/>one subcommand per operation"]
    T --> N["name from operationId<br/>in kebab-case"]
    N -. "no operationId" .-> M["fall back to<br/>method + path"]
```

## Generated commands

Each operation becomes a subcommand. The operation's parameters map onto the
command line as follows:

```mermaid
flowchart LR
    O["spec operation"] --> P["parameters"]
    P -- path --> A["positional args,<br/>ordered by appearance"]
    P -- query --> B["--q-{name} flag"]
    P -- header --> C["--h-{name} flag"]
    P -- cookie --> D["--c-{name} flag"]
    B & C & D --> S["flag names lowercased and<br/>sanitized to [a-zA-Z0-9-]"]
    B -- "type: array" --> R["repeatable flag:<br/>--q-tags a --q-tags b"]
    R --> Q["sent as repeated query keys<br/>?tags=a&tags=b"]
    A & S --> V{"client-side<br/>validation"}
    V -- "passes, or --force" --> X[build the request]
    V -- "fails" --> E["error listing all<br/>missing/invalid values"]
```

| Parameter location | Becomes        | Example                  |
|-------------------|----------------|--------------------------|
| path              | positional args, ordered by appearance | `karl get-pet {petId}` |
| query             | `--q-{name}` flag | `karl get-pets --q-limit 10` |
| header            | `--h-{name}` flag | `karl get-pets --h-accept application/json` |
| cookie            | `--c-{name}` flag | `karl get-pets --c-session abc123` |

Flag names are lowercased and sanitized to `[a-zA-Z0-9-]` (underscores become
hyphens).

A query parameter declared as `type: array` gets a repeatable flag: pass it
once per value, and karl sends them as repeated query keys (`--q-tags a
--q-tags b` → `?tags=a&tags=b`), the OpenAPI default for arrays without a
`style`/`explode` override.

### Parameter validation

Before sending a request, karl checks the values you supplied against the
constraints the spec declares:

- **Required** query, header, and cookie parameters must be provided; missing
  ones are reported together in a single error.
- **enum**, **pattern**, and numeric **minimum/maximum** constraints are
  enforced on positional path arguments and flag values alike.

The global `--force` flag skips all client-side validation and sends the
request exactly as given.
