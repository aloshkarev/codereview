# Extending crev

## Add an analyzer through configuration

Analyzers are YAML only. No Go change is required if the output format is
already in `internal/analyzers/adapters.Registry()`.

```yaml
analyzers:
  - name: ruff
    command: ruff
    args: ["check", "--output-format=json", "{{.Files}}"]
    languages: ["python"]
    format: ruff-json
    timeout: 60s
    optional: true
```

Rules:

- `name` unique. `command` must be on `PATH` inside the job/image.
- `{{.Files}}` becomes one argument per changed file.
- `languages` restricts by diff language. Empty `languages` on the
  analyzer means unrestricted. An empty language list **on the run**
  skips every analyzer.
- `optional: true` (as in the reference YAML): missing binary is a skip.
  `optional: false` plus a missing binary degrades the review.
- `format` must be a registry key:

  `clang-tidy-text`, `clang-format-diff`, `cppcheck-xml`, `clippy-json`,
  `rustfmt-diff`, `govet-text`, `staticcheck-json`, `golangci-lint-json`,
  `ruff-json`, `mypy-json`, `sarif`, `format-diff`.

A tool that emits SARIF can use `format: sarif` without a new adapter.
A tool whose text format is not in the registry needs a Go parser under
`internal/analyzers/adapters/` and a registry entry — that is a code
change, not configuration.

The default image contains clang-tidy, clang-format, cppcheck, ruff,
mypy, and semgrep. clippy, rustfmt, go vet, staticcheck, and
golangci-lint need a language-specific image (`WITH_GO_ANALYZERS`,
`WITH_RUST_ANALYZERS`). Doctor SKIP on those names is expected in the
default image.

## Add a rule pack

Packs are **embedded** (`internal/rules/packs/<id>/`). `review.packs` can
only overlay identifiers in `config.KnownPackIdentifiers()`. An unknown
key is a validation error; you cannot introduce a new pack from YAML.

To add a pack:

1. Create `internal/rules/packs/<id>/pack.json` and `system.tmpl`.
2. Add `<id>` to `KnownPackIdentifiers()` in `internal/config/config.go`.
3. Keep `id` in `pack.json` identical to the directory name.
4. Set `risk_class` to one of the eight classes (or `architecture`).
   Language-specific packs use ids such as `concurrency.go`.
5. Run `go test ./internal/rules/ ./internal/config/` — tests require the
   registry and the identifier list to match.

YAML overlay only:

```yaml
review:
  packs:
    performance:
      enabled: false
    security:
      severity_cap: critical
      min_confidence: 0.75
```

Lookup is `class.language` then agnostic `class`. Disabling
`concurrency.go` does not disable `concurrency`.

## Add a context provider

`app.Review` always constructs the builtin tree-sitter provider. Additional
providers in `context.providers` with `type: mcp` and `enabled: true` are
wrapped in a `Multi` provider.

MCP is optional and untrusted about its own currency. Fetch degrades to
an empty pack, a note, and `FreshnessUnknown` with a nil error when the
server is missing, slow, unallowlisted, or returns an error. That does
not fail the review by itself.

`tools` is deny-by-default. `mapping` entries must name a tool on that
list. Kinds: `definitions`, `callers`, `impact`, `tests`, `api_contract`.

## Point the MCP provider at CodeCortex

Verified against the CodeCortex tree at
`/run/media/alex/artefacts/projects/open/codecortex` and a local
`cortex` binary (`/home/alex/.local/bin/cortex`):

```text
Usage: cortex mcp start [OPTIONS]
```

stdio is the default transport (the mode crev's MCP client uses:
`CommandTransport` on `command` + `args`). This matches
`crates/cortex-cli` (`cortex mcp start`) and `configs/crev.yaml`.

```yaml
context:
  providers:
    - type: mcp
      name: codecortex
      command: cortex
      args: ["mcp", "start"]
      cwd: /absolute/path/to/the/repo/under/review
      env: {}
      tools:
        - get_patch_context
        - get_api_contract
        - get_impact_graph
        - get_test_context
      timeout: 60s
      startup_timeout: 15s
      call_timeout: 30s
      mapping:
        definitions: get_patch_context
        callers: get_impact_graph
        impact: get_impact_graph
        tests: get_test_context
        api_contract: get_api_contract
      enabled: true
```

`cwd` should be the repository being reviewed so CodeCortex can see that
project's index. An empty `cwd` (reference YAML) uses the crev process
working directory — correct for `crev serve` only when that process was
started inside the mapped checkout.

`cortex` must be on `PATH` inside the job/image. The default crev image
does **not** ship CodeCortex. Leave `enabled: false` (CI default) when
the binary is absent; doctor then does not even list the MCP check
(disabled providers are skipped). Enable it only where `cortex` is
installed and the graph index for that repo is populated.

Default mapping is also `internal/context.MCPToolMapping`.
`find_all_usages` exists in CodeCortex but is a stub and is not on the
allowlist.

This invocation was verified with `cortex mcp start --help` (stdio
default). An end-to-end Fetch against a live FalkorDB index was not run
in this packaging task.
