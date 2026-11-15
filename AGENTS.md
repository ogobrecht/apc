# AGENTS.md

## Project overview

`apc` (**a**nother **p**odman **c**ompose, **a** **p**od **c**li, **a** **p**layground **c**ommander, ...) is a Go-based CLI tool for managing Podman pods based on an `apc.toml` config file.

The project should provide:

- A simple, predictable command-line interface named `apc`.
- Declarative project configuration in `apc.toml`.
- Automatic discovery of `apc.toml` in the project root or any top-level subdirectory.
- A TUI dashboard for inspecting and managing pods.
- Commands to validate, create, start, stop, restart, inspect, and remove the project pod.
- `apc pull` to prefetch all service and client images and all defined downloads.
- Certificate management: a per-pod root CA plus one certificate per service, signed by that root.
- User-defined custom commands runnable inside or outside the project's services.
- Generation of an `apc.json` file on every invocation so services can consume the pod configuration without parsing TOML.
- Clear feedback for errors, missing binaries, invalid configuration, and Podman failures.
- Cross-platform support, with Linux, macOS, and Windows as the primary targets.
- Keep platform-specific behavior behind small, testable abstractions and use platform-appropriate paths, permissions, process handling, and certificate trust-store integration.

## Why pods: the localhost model

The core motivation for using Podman pods instead of Docker/Podman Compose is networking:

- All containers in a Podman pod share the same network namespace, so every service can reach every other service in the same pod via `localhost`, on any port — published or not.
- This does not work in Docker/Podman Compose, where each container gets its own network namespace and services must be addressed by service name.
- The main use case is OpenID Connect (OIDC) authentication flows that involve both the host browser and services inside the pod: an identity provider callback URL pointing at `localhost` works uniformly for the browser on the host and for services inside the pod.

Design consequences:

- Never assume services communicate via service names or a custom DNS scheme; the default communication model inside a pod is `localhost:<port>`.
- Port publishing to the host is only needed for ports the host or external tools must reach directly.
- Documentation and examples should consistently demonstrate the `localhost` model, especially for OIDC scenarios.
- When adding networking features, preserve this property; do not silently move services into separate network namespaces.

Podman manages pods as groups of containers: `podman pod create` creates the pod, containers can be added with `podman create --pod`, and the pod is then started and managed with Podman commands.

## Technology choices

Use the following stack unless there is a strong reason to change it:

- **Language:** Go.
- **CLI framework:** Cobra.
- **Configuration:** TOML via `github.com/pelletier/go-toml/v2` (or `github.com/BurntSushi/toml` if a requirement arises).
- **JSON output:** Go standard library `encoding/json`.
- **TUI:** Bubble Tea, Bubbles, and Lipgloss.
- **Certificates:** Go standard library `crypto/x509`, `crypto/ecdsa`, and `crypto/tls`, following the design of [mkcert](https://github.com/FiloSottile/mkcert) (a Go tool that creates a local CA, installs it into the system trust store, and issues locally-trusted certificates from it).
- **Testing:** Go standard `testing` package; table-driven tests where appropriate.
- **Formatting and static analysis:** `gofmt`, `go vet`, and `staticcheck`.

Before adding a dependency, check whether the Go standard library already provides the capability. Prefer well-maintained, permissively licensed dependencies.

## Repository layout

Use this structure as the default:

```text
.
├── cmd/
│   └── apc/
│       └── main.go
├── internal/
│   ├── cli/
│   ├── config/
│   │   ├── discovery/
│   │   ├── validate/
│   │   └── export/
│   ├── podman/
│   ├── certs/
│   ├── downloads/
│   ├── commands/
│   ├── model/
│   ├── service/
│   └── tui/
├── test/
├── docs/
├── .github/
│   └── workflows/
├── apc.toml
├── go.mod
├── go.sum
├── Makefile
├── README.md
└── AGENTS.md
```

### Directory responsibilities

- `cmd/apc/` contains only the `main` entry point.
- `internal/cli/` defines Cobra commands, flags, help text, and argument validation.
- `internal/config/discovery/` finds `apc.toml` and enforces the single-config rule.
- `internal/config/validate/` validates the parsed configuration before any Podman call.
- `internal/config/export/` writes the parsed configuration to `apc.json`.
- `internal/podman/` wraps Podman CLI invocations and parses their output.
- `internal/certs/` implements root CA and service certificate generation.
- `internal/downloads/` implements the download logic for the `downloads` section and `apc pull`.
- `internal/commands/` implements user-defined custom commands from the `commands` section.
- `internal/model/` contains domain types such as `Pod`, `Service`, `Download`, `Certificate`, and `CustomCommand`.
- `internal/service/` contains orchestration logic that translates configuration into Podman operations.
- `internal/tui/` contains Bubble Tea models, views, update logic, and styling.
- `test/` contains integration tests and fixtures.
- `docs/` contains user-facing documentation and design notes.

Keep business logic out of `cmd/` and `internal/tui/`. The CLI and TUI should be thin adapters over services in `internal/service/`.

## Build and development commands

Run these commands from the repository root:

```bash
# Format code
gofmt -w .

# Static analysis
go vet ./...

# Run all tests
go test ./...

# Run tests with race detection
go test -race ./...

# Build the binary
go build -o bin/apc ./cmd/apc

# Run the CLI locally
go run ./cmd/apc --help

# Validate the example configuration
go run ./cmd/apc validate
```

If a `Makefile` exists, prefer its targets:

```bash
make fmt
make vet
make test
make build
```

## Required checks

Before considering any code change complete, run:

```bash
gofmt -w .
go vet ./...
go test ./...
```

If the change affects concurrency, networking, file handling, or Podman process execution, also run:

```bash
go test -race ./...
```

Fix all failures before finishing a task. Do not disable, skip, or weaken tests to make a change pass.

## Code style

- Use idiomatic Go and follow the conventions in *Effective Go*.
- Use `gofmt` formatting; do not manually format code.
- Keep exported identifiers documented with clear Go doc comments.
- Return errors rather than panicking for expected failure conditions.
- Wrap errors with `%w` and add useful context, for example: `fmt.Errorf("load config %q: %w", path, err)`.
- Use context cancellation and timeouts for external process calls and downloads.
- Avoid global mutable state.
- Prefer dependency injection over package-level singletons.
- Keep functions small and focused; extract helpers when a function becomes difficult to test.
- Use table-driven tests for validation, parsing, discovery, and command behavior.
- Do not commit generated files, binaries, editor settings, or local environment files.

## Configuration: `apc.toml`

`apc.toml` is the declarative interface for `apc`. It must be human-readable, versionable, and suitable for committing to a repository.

### Config discovery

- `apc` looks for `apc.toml` in the current directory and its project root.
- The config file may live in the project root or in any single top-level subdirectory of the project.
- If more than one `apc.toml` is found in the project root and its top-level subdirectories, `apc` must fail with an error listing all found paths and asking the user to keep exactly one.
- Discovery must not recurse into nested subdirectories beyond the top level, and must not follow symlinks out of the project.
- An explicit `--config <path>` flag overrides discovery and points at one specific file.
- The directory containing `apc.toml` is the config directory; all relative paths in the config (downloads, certificates) resolve against it.

### Schema

One `apc.toml` describes exactly one pod. Design the schema around these top-level sections:

- General pod settings: name, labels, and optional publish settings.
- `[[services]]`: the usual service attributes — image/container, command, arguments, environment, ports, volumes, dependencies, restart policy, and healthchecks.
- `[[clients]]`: the same attributes as services, for on-demand containers used by custom commands.
- `[[downloads]]`: files the project needs, each with `source` and `target`.
- `[[certificates]]`: certificates the project needs (see the certificates section below).
- `[[commands]]`: user-defined `apc` commands with `name`, `command`, and an optional `service`/`container` attribute defining where the command runs.

Example skeleton:

```toml
version = 1

[pod]
name = "my-project"

[[services]]
name = "web"
image = "docker.io/library/nginx:latest"
ports = ["8080:80"]

[[services]]
name = "api"
image = "ghcr.io/example/api:latest"
command = ["./api", "--port", "8081"]

[[clients]]
name = "migrate"
image = "ghcr.io/example/api:latest"
command = ["./migrate"]

[[downloads]]
source = "https://example.com/tool/1.2.3/tool-linux-amd64.tar.gz"
target = "./downloads/tool.tar.gz"

[[certificates]]
name = "web"
san = ["localhost", "web.localhost"]

[[commands]]
name = "migrate"
command = ["./migrate", "up"]
service = "api"

[[commands]]
name = "db-migrate"
command = ["./migrate", "up"]
client = "migrate"

[[commands]]
name = "status"
command = ["podman", "pod", "ps"]
```

### Configuration rules

- Validate the TOML schema before using it and before executing any Podman command.
- Reject unknown top-level keys and unknown fields with precise error messages including line information where available.
- Require unique service names, client names, download names, certificate names, and command names. Service and client names must not conflict.
- Validate custom command targets: `service` must name a configured service and `client` must name a configured client; a command may target at most one of them.
- Validate port mappings, image references, volume paths, environment variable syntax, download URLs, and certificate SANs before execution.
- Do not silently ignore invalid configuration.
- Never mutate the user's `apc.toml` unless a command is explicitly designed to do so.
- Keep the schema documented in `docs/` and versioned via the `version` field.

### Services and clients

- Services are the long-lived containers managed by `apc start`, `apc stop`, and related pod lifecycle commands.
- Clients use the same configuration attributes as services, but `apc start` does not start them as long-lived containers.
- A custom command may specify `client = "<name>"` to run its command in that configured client container. The client container is created in the project pod for that invocation and automatically removed when the command terminates, including when it exits unsuccessfully.
- If a container for that client is already running, create another container rather than reusing or stopping it. Give each concurrent/overlapping instance a unique name by appending `_2`, `_3`, and so on to the client container name.
- `apc pull` pulls images for both services and clients.

### Service lifecycle and logs

- `apc start` and `apc stop` accept zero or more service names. With no names, they operate on all configured services; with names, they operate only on the named services. Validate all names before making Podman calls and report unknown names clearly.
- Before starting services, `apc start` checks whether every required service/client image and configured download is available locally. If any are missing, run the same pull logic as `apc pull` to fetch the missing resources, and stop with a clear error if pulling fails.
- `apc start` ensures the project pod exists before starting services. If it does not exist, create it by reusing the same service logic as `apc pod create`.
- `apc logs` displays logs from all services by default and accepts zero or more service names to limit output to those services. Support `-f` and `--follow` to continue streaming new log output.
- Prefix each log line with its service name. When output is a terminal, use distinct colors per service; keep prefixes readable and avoid color escape sequences when output is redirected or piped.

### Pod and container names

- Prefix every container name with the pod name, replacing spaces in the pod name with `-`.
- Name the automatically created Podman infra container using the same prefix and the `infra` suffix. For example, pod `pod name` has service container `pod-name-db` and infra container `pod-name-infra`.
- Apply the same naming convention to client containers, adding the `_2`, `_3`, etc. instance suffix when a prior instance of that client is running.

## `apc.json`: exported pod configuration

On every invocation of `apc`, the fully parsed and validated configuration is written to `apc.json` in the config directory (next to `apc.toml`).

Purpose: services inside the pod can consume the pod configuration in an easy way — by reading a JSON file — without the need to parse TOML or hardcode values.

Rules:

- Write `apc.json` on every invocation, after successful validation, before running the requested command.
- If validation fails, do not write a stale or partial `apc.json`; leave the previous file untouched.
- Write atomically: write to a temporary file and rename it, so readers never see partial content.
- Include resolved values: normalized service definitions, ports, environment, certificate paths, download targets, and custom commands.
- Treat `apc.json` as a generated artifact: never commit it, add it to `.gitignore`, and never edit it by hand.
- Keep the JSON schema stable and documented in `docs/`; add fields in a backward-compatible way, and version the schema alongside the TOML schema.
- Services should be able to mount or read `apc.json` easily, for example by mounting the config directory into the pod.
- Unit tests must cover both the JSON structure and the atomic-write behavior.

## Downloads and `apc pull`

The `downloads` section defines files the project needs, each with a `source` and a `target` attribute.

- `apc pull` fetches all images referenced by services and clients, plus all files defined in `downloads`.
- Download `source` may be a URL or a local path; validate schemes explicitly.
- `target` paths are resolved relative to the config directory.
- Fail with a clear error if a download fails, and never leave a partially written file at `target` (use atomic writes).
- Skip downloads whose target already exists and matches an expected checksum, if checksums are provided.
- Support resumable downloads or at least safe retries for large files.
- Show progress for long-running downloads.
- Image pulls use Podman (for example `podman pull`) and report per-image results; a failed pull must not silently succeed.
- Do not execute downloaded files automatically; downloading and executing are separate concerns.

## Certificates

The `certificates` section defines certificates the services need. The intended model is:

- One root CA certificate per pod, generated and managed by `apc`.
- One certificate per configured service, signed by that root CA.
- The user only needs to add the pod's root certificate to the OS certificate store once; all service certificates are then trusted.

Implementation guidance:

- Base the implementation on Go's standard library (`crypto/x509`, `crypto/ecdsa`, `crypto/tls`), following the design of [mkcert](https://github.com/FiloSottile/mkcert), which is itself written in Go, creates a local CA, optionally installs it into the system trust store, and issues locally-trusted certificates from it. Its BSD-licensed source is a good reference for trust-store handling across Linux, macOS, and Windows.
- Generate the root CA once per project/pod and store it in a well-known location inside the project (for example `.apc/ca/`), ignored by git.
- Generate one leaf certificate per service with SANs for `localhost`, the service name, and any user-configured SANs, since in-pod services reach each other via `localhost`.
- Certificate definitions may optionally specify certificate and private-key output paths. Resolve relative paths against the config directory; when omitted, use the project-managed defaults. Validate configured paths and expose the resolved paths in `apc.json`.
- Write certificates and keys with restrictive file permissions (for example `0600`).
- Never commit CA keys or service keys; add their locations to `.gitignore`.
- Expose certificate paths in `apc.json` so services can find them.
- Provide a command (for example `apc cert install`) that prints or installs the root CA into the OS trust store, and a way to print its path (similar to `mkcert -CAROOT`).
- Regenerate service certificates when their SANs change; detect this by comparing the existing certificate against the desired configuration.
- Document explicitly that the root CA is for local development only and must not be used in production.
- Do not log private keys, and never copy keys into container images.

## Custom commands

The `commands` section lets users define additional `apc` commands with these attributes:

- `name`: the subcommand name, exposed as `apc <name>`.
- `command`: the command to run, with optional arguments.
- `service` (optional): the service/container in which the command runs via `podman exec`. If omitted, the command runs on the host in the config directory.

Rules:

- Validate at config-load time that `service` references an existing service and that `name` does not collide with built-in commands.
- Run commands with the same working-directory and environment conventions as the rest of `apc`; resolve relative paths against the config directory.
- Stream stdout/stderr of the executed command to the terminal.
- Propagate the command's exit code to the `apc` process.
- Document custom commands in `apc --help` and in the TUI where appropriate.

## Podman integration

All Podman interaction belongs in `internal/podman/`.

- Use the Podman CLI through `exec.CommandContext`, not direct daemon APIs, unless there is a documented reason.
- Always pass a context with a sensible timeout for external commands.
- Capture stdout, stderr, and exit codes.
- Parse only the output that is necessary; prefer machine-readable output such as JSON when Podman supports it.
- Treat Podman stderr as user-facing diagnostic information; do not swallow it.
- Map Podman failures to clear `apc` errors, including the failed command and relevant stderr.
- Do not run `podman` commands during unit tests.
- Use interfaces and fake implementations for Podman execution in unit tests.
- Integration tests that require Podman must be skipped when Podman is unavailable.

## Safety and destructive operations

Be conservative with operations that can affect user workloads.

- `create`, `start`, `stop`, `restart`, and `remove` must show what will happen before acting in interactive mode.
- Require an explicit flag such as `--yes` or `--force` for non-interactive destructive operations.
- Never remove a pod, container, volume, or network unless the user explicitly requested that action.
- Do not delete unknown resources discovered on the system.
- Do not expose host sockets, privileged containers, or host filesystem writes by default.
- Warn before overwriting existing resources, including downloaded files and certificates.
- Never log secrets, tokens, passwords, or full environment variable values.

## TUI dashboard

The TUI is a dashboard, not a replacement for the CLI.

Initial dashboard scope:

- Display the pod defined in `apc.toml` and the current state of its services.
- Show containers, images, ports, certificates, downloads, and custom commands.
- Support refresh, filtering, selection, and help.
- Use keyboard shortcuts such as:
  - `q` or `Ctrl+C`: quit
  - `r`: refresh
  - `?`: help
  - Arrow keys or `j`/`k`: navigate
  - `Enter`: inspect selected service
- Keep the TUI responsive; never block the UI thread on a Podman call or download.
- Use Bubble Tea commands for asynchronous operations.
- Show loading, empty, error, and stale-data states clearly.
- Do not perform destructive actions directly from the TUI without an explicit confirmation flow.

The TUI should read from the same service layer as the CLI. Do not call `internal/podman` directly from TUI components.

## Testing standards

- Add or update tests for every behavior change.
- Use table-driven tests for parsers, validators, discovery logic, formatters, and CLI flag handling.
- Test error paths: invalid TOML, two `apc.toml` files in one project, missing Podman, failed downloads, certificate generation failures, and malformed Podman output.
- Use small fixtures in `test/` rather than generating large test data inline.
- Keep unit tests fast and hermetic; they must not require Docker, root privileges, network access, or a running Podman daemon.
- Integration tests must be clearly marked and skipped when Podman is unavailable.
- Test `apc.json` generation against golden files, including atomic-write behavior.
- When fixing a bug, first add a failing test that reproduces it, then implement the fix.

## Documentation

- Update `README.md` when adding or changing user-facing commands, flags, configuration fields, or behavior.
- Add examples to `docs/` for nontrivial workflows, especially the OIDC/localhost use case that motivates the project.
- Keep command help text concise, accurate, and example-driven.
- Document every new `apc.toml` field, including defaults and validation rules, and the corresponding `apc.json` representation.
- Do not claim features that are not implemented.

## Git and pull requests

- Use concise, imperative commit messages, for example: `Add config discovery with duplicate detection`.
- Keep each commit focused on one logical change.
- Do not commit unrelated formatting changes.
- Include tests with functional changes.
- For pull requests, provide:
  - A short summary of the change.
  - Motivation and user-visible behavior.
  - Testing performed.
  - Any breaking changes or migration notes.
- Do not push directly to `main` unless the project owner explicitly requests it.

## Agent boundaries

When working on this repository:

1. Read the relevant source files before changing them.
2. Make the smallest change that solves the requested task.
3. Preserve existing public behavior unless a change is explicitly requested.
4. Ask before introducing a new dependency, changing the public CLI interface, changing the `apc.toml` or `apc.json` schema, or altering security-related behavior (especially certificate generation and trust-store handling).
5. Do not invent configuration fields, commands, or Podman behavior that have not been requested.
6. Do not execute destructive Podman commands without explicit confirmation.
7. Do not claim that a feature works without running the relevant tests or clearly stating what remains untested.
8. Run all required checks after making changes.

## Useful first tasks

When starting implementation, work in this order:

1. Initialize the Go module and repository layout.
2. Add Cobra with a root command and `--version`.
3. Implement config discovery, including the duplicate-`apc.toml` error.
4. Implement `apc validate` for `apc.toml`.
5. Implement `apc.json` export with atomic writes.
6. Add a Podman executor interface with a fake implementation.
7. Implement `apc pod list` / `apc ps` using mocked or real Podman output.
8. Add `apc pod create`, `start`, `stop`, and `remove`.
9. Implement `apc pull` for images and downloads.
10. Implement certificate generation (root CA plus service certificates).
11. Implement custom commands from the `commands` section.
12. Build the Bubble Tea dashboard with mock data first.
13. Connect the dashboard to the service layer.
14. Add integration tests and GitHub Actions CI.
