# karl

karl is a command-line client whose commands are generated dynamically at runtime
from an OpenAPI or Swagger specification. There is no code generation step, no
client library to maintain, and nothing to keep in sync with the API. Run it in a
directory containing a spec file and one subcommand per API operation appears:

```
$ karl get-pets --q-limit 10
```

## How it works

karl scans the current directory for a specification file, in this order of
priority:

1. `openapi.json`
2. `openapi.yaml`
3. `swagger.json`
4. `swagger.yaml`

Both OpenAPI 3.x and Swagger 2.0 are supported. The spec is parsed and a cobra
command tree is built from it: one subcommand per operation, named after the
operation's `operationId` in kebab-case (falling back to method + path when
there is none).

## Generated commands

Each operation becomes a subcommand. The operation's parameters map onto the
command line as follows:

| Parameter location | Becomes        | Example                  |
|-------------------|----------------|--------------------------|
| path              | positional args, ordered by appearance | `karl get-pet {petId}` |
| query             | `--q-{name}` flag | `karl get-pets --q-limit 10` |
| header            | `--h-{name}` flag | `karl get-pets --h-accept application/json` |
| cookie            | `--c-{name}` flag | `karl get-pets --c-session abc123` |

Flag names are lowercased and sanitized to `[a-zA-Z0-9-]` (underscores become
hyphens).

## Making requests

- **GET, HEAD, DELETE, OPTIONS, TRACE** are executed as real HTTP requests.
- **POST** operations with a request body open `$EDITOR` (falling back to `vi`)
  pre-populated with an example request body (the spec's declared example if
  present, otherwise one generated from the body schema). The edited file is sent
  as the request body.
- **PUT** and **PATCH** first fetch the current representation of the resource
  with a GET request, open it in `$EDITOR`, and send the saved file as the body.
  If the GET fails, the editor is pre-populated with an example body generated
  from the spec when one is declared.
- Operations with non-standard methods (e.g. WebDAV's `PROPFIND`) are printed as
  a dry run.

YAML and JSON request bodies are presented in the editor as YAML and converted
back to the media type the spec declares before sending. Bodies with any other
media type (e.g. `application/xml`) are presented and sent verbatim: the bytes
saved in the editor are sent unchanged with the spec's `Content-Type`.

## Base URL

The base URL is taken from the spec (`servers` for OpenAPI 3.x,
`host`/`basePath`/`schemes` for Swagger 2.0). Two things can override it, in
order of precedence:

1. The `KARL_BASE_URL` environment variable
2. The API's `baseURL` field in the configuration file (see below)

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
logLevel: info          # debug, info (default), warn, error (optional)
apis:                   # optional list of APIs (see below)
  - name: petstore
    spec: ./openapi.yaml
    baseURL: https://api.example.com/v1
    cacheTTL: 1h         # how long a fetched remote spec stays cached (optional, default 3600s)
    inject:
      - command: aws secretsmanager get-secret-value --secret-id prod --query SecretString --output text
        into: header
        name: Authorization
        sensitive: true
```

- `httpTimeout` bounds how long a single HTTP request may take (default 30s).
- `logLevel` sets the default log level (see [Logging](#logging)).
- Each `apis` entry declares one API: a `name`, a `spec` (a filesystem path,
  or an `http`/`https` URL; relative paths resolve against the directory of the
  configuration file), an optional `baseURL` override, an optional `cacheTTL`
  (a Go duration string such as `1h30m`, bounding how long a fetched remote
  spec stays cached; default 3600s), and an optional `inject` list.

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

## Injected headers

An API's `inject` list declares rules naming a command whose output becomes the
value of a request header (e.g. a bearer token fetched from a credential
helper):

```yaml
apis:
  - name: petstore
    spec: ./openapi.yaml
    inject:
      - command: echo "Bearer $(gh auth token)"
        into: header
        name: Authorization
        sensitive: true
```

- `into` names the part of the request the command output is injected into. It defaults to `header`; currently **only** `into: header` is supported (`query` and `path` are recognized but rejected).
- A `command` declared as a YAML string runs through the shell (`sh -c`); a
  command declared as a list of arguments runs without a shell.
- `sensitive: true` masks the header's value in karl's diagnostic output (e.g.
  debug-level request logs).
- Explicit `--h-*` flags take precedence over injected header values.
- Commands time out after 30 seconds.
- When an API's `spec` is an `http`/`https` URL, karl fetches the
  specification over HTTP, applying the API's `inject` rules as request
  headers on that fetch, and caches the response under the XDG cache
  directory (`$XDG_CACHE_HOME/karl`, defaulting to `~/.cache/karl`) for the
  API's `cacheTTL` (default 3600 seconds); while the cached entry is fresh,
  no fetch occurs.

## Logging

Diagnostics are written to stderr and filtered by log level, which can be set
three ways, in order of precedence:

1. The `--log-level` flag
2. The `KARL_LOG_LEVEL` environment variable
3. The `logLevel` key in the configuration file

| Level   | Shows                                              |
|---------|----------------------------------------------------|
| `debug` | full request/response incl. headers (sensitive values masked) |
| `info`  | status line + response body contents (default)     |
| `warn`  | non-fatal warnings                                 |
| `error` | fatal errors only                                   |

## Output

The `--output` flag determines the format karl uses for the response body it
writes to stdout:

| Value     | Behavior                                                                             |
|-----------|--------------------------------------------------------------------------------------|
| `default` | nothing on stdout; diagnostics go to stderr per the log level                        |
| `json`    | the response body is written to stdout as-is so it can be piped into other tools     |
| `yaml`    | the response body is written to stdout converted to YAML (the default)               |

`--output json` and `--output yaml` are meant for pipelines, e.g.
`karl --output json list-books | jq .`. Diagnostics on stderr are unaffected
by the flag and remain controlled by the log level.

## Environment variables

| Variable          | Purpose                                                        |
|-------------------|----------------------------------------------------------------|
| `KARL_CONFIG`     | path to the configuration file to use                          |
| `KARL_API`        | name of the API to generate commands from                      |
| `KARL_BASE_URL`   | overrides the base URL derived from the spec and the config     |
| `KARL_LOG_LEVEL`  | log level (see [Logging](#logging))                           |
| `EDITOR`          | editor used to compose request bodies (falls back to `vi`)      |
| `XDG_CONFIG_HOME` | locates the user-global configuration directory                 |
| `XDG_CACHE_HOME`  | locates the user cache directory (cached remote specs)          |

## Shell completion

karl provides shell completion for subcommands, flags, and flag values (`--api`
and `--log-level` are completed from the configuration, and `--output` from the
supported format names):

```sh
karl completion bash > /etc/bash_completion.d/karl
karl completion zsh > "${fpath[1]}/_karl"
karl completion fish > ~/.config/fish/completions/karl.fish
```

Static completion scripts for bash, zsh, and fish also live in
[`completions/`](./completions).

## Other commands

- `karl version`: print the version, commit, and build date
- `karl --help`: usage summary and examples; this README is the full reference,
  and `karl <command> --help` gives per-operation help