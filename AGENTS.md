# AGENTS.md

## Project

`apc` (a pod cli / a playground commander / another podman compose) is a Go CLI for managing one Podman pod from an `apc.toml` project configuration. The central networking model is that services in a Podman pod share a network namespace and communicate through `localhost:<port>`.

APC is insecure by design and intended only for local development and prototyping. Follow the [safety rules](docs/implementation.md#safety) for configuration values and diagnostics.

## Source of truth

- The public command surface and its currently decided behavior are defined in [docs/cli-contract.md](docs/cli-contract.md).
- Configuration, schema, discovery, and JSON export requirements are in [docs/configuration.md](docs/configuration.md).
- Architecture, Podman, certificates, downloads, TUI, safety, and testing requirements are in [docs/implementation.md](docs/implementation.md).
- User-facing documentation belongs in `README.md` and `docs/`. Keep these requirements and the implementation aligned; do not claim unimplemented behavior.

When a requirement remains undecided, record it under “Open decisions” in the relevant document. Do not silently choose a public CLI or configuration behavior.

## Development rules

- Ignore `workdir/`; it is private user material. Do not read, edit, or use its contents as project requirements unless explicitly asked.
- Use Go and Cobra; use TOML specifically via `github.com/pelletier/go-toml/v2`. Preserve the parsed TOML fields in the JSON export and add the derived `env` object as specified in [docs/configuration.md](docs/configuration.md#configuration-json-export). Use standard-library `encoding/json` and prefer the standard library before adding dependencies.
- Keep `cmd/apc/` to the entry point. Keep business logic out of the CLI and TUI adapters; put orchestration in `internal/service/`.
- Read relevant source before editing. Make the smallest change that solves the requested task and preserve existing public behavior unless asked to change it.
- When changing configuration fields or CLI behavior, check the [dashboard views](docs/implementation.md#tui). Update affected dashboard code, documentation, and regression coverage in the same change.
- Use idiomatic Go, `gofmt`, documented exported identifiers, wrapped errors, context cancellation/timeouts for external processes and downloads, and dependency injection instead of global mutable state.
- Ask before adding a dependency, changing the public CLI or config/JSON schema, or changing security-sensitive certificate/trust-store behavior.
- Never run destructive Podman operations unless explicitly requested. Do not add automatic masking of configuration values. Avoid dumping credentials or private key material into diagnostics.
- Do not commit generated files, binaries, editor settings, or local environment files. Keep commits focused with concise imperative messages; do not push directly to `main` unless explicitly asked.
- Include a **Release impact** section in every pull request. Change the CLI version only in a dedicated release pull request. Follow the [CLI versioning policy](docs/versioning.md).

## Required checks for code changes

Run from the repository root before considering a code change complete:

```sh
gofmt -w .
go vet ./...
go test ./...
```

For changes involving concurrency, networking, file handling, or Podman process execution, also run `go test -race ./...`. Do not disable or weaken tests to make a change pass. Do not claim behavior works without running relevant checks or stating what remains untested.

## Agent skills

### Issue tracker

Track issues in GitHub Issues. See `docs/agents/issue-tracker.md`.

### Triage labels

Use the default triage labels. See `docs/agents/triage-labels.md`.

### Domain docs

Use a single-context domain layout. See `docs/agents/domain.md`.
