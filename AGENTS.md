# AGENTS.md

## Project

`apc` (a pod cli / a playground commander / another podman compose) is a Go CLI for managing one Podman pod from an `apc.toml` project configuration. The central networking model is that services in a Podman pod share a network namespace and communicate through `localhost:<port>`.

Do not use it for production - it is insecure by design and meant for local development and prototyping.

## Source of truth

- The public command surface and its currently decided behavior are defined in [docs/cli-contract.md](docs/cli-contract.md).
- Configuration, schema, discovery, and JSON export requirements are in [docs/configuration.md](docs/configuration.md).
- Architecture, Podman, certificates, downloads, TUI, safety, and testing requirements are in [docs/implementation.md](docs/implementation.md).
- User-facing documentation belongs in `README.md` and `docs/`. Keep these requirements and the implementation aligned; do not claim unimplemented behavior.

When a requirement remains undecided, record it under “Open decisions” in the relevant document. Do not silently choose a public CLI or configuration behavior.

## Development rules

- Ignore `workdir/`; it is private user material. Do not read, edit, or use its contents as project requirements unless explicitly asked.
- Use Go and Cobra; use TOML specifically via `github.com/pelletier/go-toml/v2`. Export the parsed TOML data as-is using standard-library `encoding/json`. Prefer the standard library before adding dependencies.
- Keep `cmd/apc/` to the entry point. Keep business logic out of the CLI and TUI adapters; put orchestration in `internal/service/`.
- Read relevant source before editing. Make the smallest change that solves the requested task and preserve existing public behavior unless asked to change it.
- Use idiomatic Go, `gofmt`, documented exported identifiers, wrapped errors, context cancellation/timeouts for external processes and downloads, and dependency injection instead of global mutable state.
- Ask before adding a dependency, changing the public CLI or config/JSON schema, or changing security-sensitive certificate/trust-store behavior.
- Never run destructive Podman operations unless explicitly requested. Never log secrets or private keys.
- Do not commit generated files, binaries, editor settings, or local environment files. Keep commits focused with concise imperative messages; do not push directly to `main` unless explicitly asked.

## Required checks for code changes

Run from the repository root before considering a code change complete:

```sh
gofmt -w .
go vet ./...
go test ./...
```

For changes involving concurrency, networking, file handling, or Podman process execution, also run `go test -race ./...`. Do not disable or weaken tests to make a change pass. Do not claim behavior works without running relevant checks or stating what remains untested.

## Suggested implementation order

1. Initialize the Go module and repository layout.
2. Add Cobra root command and `--version`.
3. Implement config discovery and duplicate detection.
4. Implement config validation and `apc validate`.
5. Implement atomic `apc.json` export.
6. Add a Podman executor interface and fake implementation.
7. Implement pod inspection/listing support needed by the CLI and TUI.
8. Implement pod lifecycle commands, with `start` creating the pod when needed.
9. Implement pulls for images and downloads.
10. Implement certificate generation and `apc certs`.
11. Implement user-defined commands.
12. Build the TUI with mock data, then connect it to the service layer.
13. Add integration tests and CI.

## Agent skills

### Issue tracker

Track issues in GitHub Issues. See `docs/agents/issue-tracker.md`.

### Triage labels

Use the default triage labels. See `docs/agents/triage-labels.md`.

### Domain docs

Use a single-context domain layout. See `docs/agents/domain.md`.
