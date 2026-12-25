# karl codebase review — proposed improvements

## Context

karl is a Go CLI that generates cobra subcommands at runtime from OpenAPI 3.x /
Swagger 2.0 specs (~4.5k LOC non-test, 11 packages, all tests green). The review
found the code well-structured and heavily commented, but with real gaps:
spec-declared constraints (required, enum, pattern, range) are extracted and
then ignored, some specs lose operations silently, and several CLI-UX sharp
edges exist. Scope confirmed with the maintainer: cover all five themes below;
enforce required parameters with an opt-out escape hatch; pre-1.0 behavior
changes are acceptable.

## Approach

Four phases, each independently shippable. Every user-visible change gets a
README update in the same commit.

### Phase 1 — Spec fidelity & correctness (A)

1. **Enforce required + validate parameter values, with `--force` opt-out.**
   - New global `--force` flag (main.go): when set, skip all client-side
     validation and send whatever the user provided.
   - New small package `internal/validate`:
     - `Required(missing []string) error` — builds one error listing every
       missing required param (query/header/cookie), instead of failing on the
       first.
     - `Value(name string, info *spec.SchemaInfo, value string) error` — checks
       enum membership, `pattern` (compiled regexp), numeric min/max, and
       integer/number type-ness. Values come from the already-extracted
       `spec.SchemaInfo`; no new spec parsing needed.
   - Wire into each generated command in `commands.CreateCommands`: after
     collecting flags in `RunE`, validate required-presence (unless `--force`)
     and each set flag's value. Mark required flags in help text (append
     ` (required)` to the flag usage string) rather than using pflag
     `MarkRequired`, because `MarkRequired` fires before RunE and cannot honor
     `--force`.
2. **Fix parameter de-duplication** — key the `seen` maps on `in + "/" + name`
   instead of name alone in `collectOpenAPIParams` / `collectSwaggerParams`
   (`internal/spec/loader.go`).
3. **Resolve Swagger 2.0 `$ref` path items** — the library leaves `PathItem.Ref`
   unresolved (confirmed in the module source). Resolve local JSON pointers
   (`#/...`) by looking the pointer up in `doc.Paths`, mirroring the existing
   manual `resolveSwaggerParameter` / `lookupSwaggerRef` pattern. External refs
   stay skipped (consistent with current tolerance for unresolvable refs).
4. **Robust `detectFormat`** — replace the 6-line YAML sniff and the
   substring-contains JSON check with: parse the bytes into a `yaml.Node`
   (JSON is valid YAML) and inspect top-level mapping keys for `openapi` /
   `swagger`. Keep the existing error strings.
5. **Flag/command name hygiene** — in `commands.CreateCommands`:
   - guard empty sanitized flag names (fall back to a generated name),
   - disambiguate colliding flag names within one command (numeric suffix),
   - disambiguate duplicate command names across operations the same way,
     logging the rename under `--verbose`.

### Phase 2 — CLI UX (B)

6. **Spec load failure is no longer silent** — `main.go:addSpecCommands`
   currently swallows parse errors; the user then sees cobra's "unknown command"
   with no cause. Print the failure to stderr (always — stderr is not part of
   stdout pipelines; README's "nothing on stderr" claim gets updated). Keep
   exit-status behavior for bare `karl -h` unchanged.
7. **`--dry-run` global flag** — when set, generated commands print the request
   they would send (method, URL, headers with sensitive masking, query, cookies,
   body) and skip execution. Extract the existing dry-run dump block in
   `commands.RunE` into a helper reused by both the unsupported-method path and
   this flag.
8. **Richer non-2xx errors** — `PerformRequest` / `FetchResource` include a
   truncated response body (first ~512 bytes) in the returned error. Exit code
   stays 1.
9. **User-Agent** — set `karl/<version>` on all outgoing requests; main passes
   the ldflags-injected `version` into httpclient (new `SetUserAgent`).

### Phase 3 — HTTP features (C)

10. **Array/repeated query parameters** — add `IsArray` to `spec.SchemaInfo`
    (set when the param schema type is `array`); `commands` registers a
    repeatable flag (`pflag.StringArrayVar`) for those; `PerformRequest` sends
    them as repeated query keys via `q.Add` instead of `q.Set`.
11. **`inject: query`** — allow `into: query` in `config.validateInjectRules`
    (currently recognized-but-rejected); `commands.applyInjectedHeaders` grows a
    query counterpart: injected values are applied only for query params the
    user did not set explicitly (exact-name match; query names are
    case-sensitive, unlike headers).
12. **`--insecure` global flag** — skip TLS verification via a custom transport
    on `httpClient`. Proxy support comes free (net/http honors HTTP(S)_PROXY /
    NO_PROXY); document it in the README instead of adding flags. Retries are
    deliberately out of scope (future work).
13. **Conditional remote-spec fetching** — store ETag/Last-Modified in a
    sidecar metadata file next to each cache entry
    (`internal/cache/cache.go`: `<hash>` + `<hash>.meta.json`); on refetch send
    `If-None-Match` / `If-Modified-Since` and treat 304 as "reuse cached
    bytes". Keeps cache entries atomic-write as today.

### Phase 4 — Hygiene & testing (D+E)

14. Refactor `httpclient.PerformRequest`'s 8 positional parameters into a
    request struct.
15. Remove dead code: the empty `for range getOrderedPathParams(...)` loop in
    `commands.CreateCommands`.
16. Add trailing newline to `.gitignore`; fix doc drift ("debug-level request
    log" comments → `--verbose`). The stray untracked, gitignored root
    `swagger.yaml` is a local dev leftover — delete it locally (testdata
    fixtures are the source of truth).
17. Fuzz tests for the hand-rolled parsers: `toKebabCase`, `sanitizeFlagName`,
    `highlight.JSON` / `highlight.YAML` (no panic, output never empty for non-empty
    input), `detectFormat`.
18. CI: add a `-race` test job to `.github/workflows/test.yml`.

## Files to modify

- `main.go` — `--force`, `--dry-run`, `--insecure` flags; load-failure warning;
  User-Agent wiring
- `internal/validate/validate.go` (new) — required/value validation
- `internal/commands/commands.go` — validation wiring, dry-run helper, array
  flags, query injection, name-collision handling, dead code
- `internal/spec/loader.go`, `internal/spec/types.go` — dedupe fix, Swagger ref
  path items, `detectFormat`, `SchemaInfo.IsArray`
- `internal/httpclient/http.go` — request struct, error context, User-Agent,
  TLS transport, repeated query values
- `internal/config/config.go` — allow `into: query`, doc drift
- `internal/cache/cache.go` — metadata sidecar for conditional fetching
- `internal/inject/inject.go` — minor: nothing structural (Values is reusable)
- tests: `main_test.go`, `internal/commands/commands_test.go`,
  `internal/spec/spec_test.go`, `internal/httpclient/http_test.go`,
  `internal/config/config_test.go`, new fuzz test files
- `README.md` — document `--force`, `--dry-run`, `--insecure`, array query
  flags, `into: query`, stderr warnings, User-Agent, proxy env vars
- `.github/workflows/test.yml` — race job; `.gitignore` newline

## Reuse

- `spec.SchemaInfo` / `MinMaxInfo` / `Pattern` — already extracted by
  `internal/spec/loader.go:extractSchemaFromJSONSchema`, currently unused by
  commands; Phase 1 consumes them as-is.
- `commands.flagOriginMap` + `cmd.Flags().Visit` (visits only changed flags —
  verified against pflag source) — the explicit-flag-wins pattern for injection
  precedence; extend to query the same way.
- `inject.Values` / `inject.SensitiveHeaders` — reused for query injection and
  masking without changes.
- `cache.Put`/`Get` atomic-write pattern — extended, not replaced, by the
  metadata sidecar.
- `helpers.PointerOr` / `helpers.ToString` — used by new validation code.
- Existing dry-run dump block in `commands.RunE` — extracted, not rewritten.

## Steps

- [x] Phase 1: `--force` flag + `internal/validate` package + required/value
      checks wired into generated commands; help-text markers
- [x] Phase 1: dedupe fix (`in+name`), Swagger `$ref` path items, robust
      `detectFormat`, flag/command name collision handling
- [x] Phase 2: stderr warning on spec load failure; `--dry-run`; truncated body
      in non-2xx errors; User-Agent
- [x] Phase 3: array query params; `into: query` injection; `--insecure`;
      conditional spec fetching (ETag)
- [x] Phase 4: PerformRequest struct refactor; dead code; .gitignore/doc fixes;
      fuzz tests; CI race job
- [x] README updates for all user-visible changes (same commits as features)

## Verification

- [x] `task check` passes after each phase (gofmt, vet, golangci-lint, tests)
- [x] `go test -race ./...` passes
- [x] Fuzz targets run clean (`go test -fuzz=Fuzz... -fuzztime=30s`) on the new
      parsers
- [x] Manual E2E against `testdata/` fixtures: required-param enforcement and
      `--force` bypass; enum/range validation rejection; Swagger 2.0 fixture with
      a `$ref` path item generates its operations; `--dry-run` prints the request
      without sending; `--insecure` against a self-signed httptest server
- [x] Remote-spec caching: second fetch within TTL hits cache; after TTL, a 304
      from a stub server reuses the cached body (extend `httpclient` test server)
