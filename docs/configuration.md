# Configuration and exported JSON

`apc.toml` is the human-readable, versioned project configuration. One file describes exactly one pod. Its containing directory is the config directory; relative download and certificate paths resolve from there.

## Discovery

- Look for `apc.toml` in the current directory and the project root. A config may be in the project root or one top-level subdirectory.
- If more than one candidate exists in the project root and its top-level subdirectories, fail with all found paths and ask the user to keep exactly one.
- Do not recurse below top-level subdirectories or follow symlinks out of the project.
- Root persistent `--config <path>` selects any specific file and overrides discovery, allowing management of different pods from any working directory.
- The directory containing the selected `apc.toml` is the config directory, the working directory for custom commands, and the base for relative paths and project-managed folders.
- **Open decision:** define how the project root is found and how the current directory relates to it.

## Schema

Use `version = 1` and these top-level sections:

- `[pod]`: name, labels, optional publish settings.
- `[[services]]`: long-lived service containers; common attributes include image/container, command, arguments, environment, ports, volumes, dependencies, restart policy, and healthchecks.
- `[[clients]]`: service-like definitions for on-demand containers used by custom commands.
- `[[downloads]]`: source and target for each required file.
- `[[certificates]]`: certificate definitions; see [implementation requirements](implementation.md#certificates).
- `[[commands]]`: custom top-level `apc` commands, with name, command, and optional execution target.

Example:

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
name = "linux tool"
source = "https://example.com/tool/1.2.3/tool-linux-amd64.tar.gz"
target = "./downloads/tool.tar.gz"

[[certificates]]
name = "web"
san = ["localhost", "web.localhost"]

[[commands]]
name = "migrate"
command = ["./migrate", "up"]
client = "migrate"
```

## Validation and invariants

- Validate TOML and schema before any Podman call. Reject unknown keys/fields with precise errors, including line information where available.
- Require unique service, client, download, certificate, and command names. Service and client names must not conflict.
- Validate custom command targets; at most one target may be selected. A service target must exist in services; a client target must exist in clients. Custom command names must not collide with built-ins.
- Validate port mappings, image references, volume paths, environment syntax, download sources, and certificate SANs before execution.
- Do not silently ignore invalid config or mutate `apc.toml` unless a command is explicitly designed to do so.
- Document fields, defaults, validation, and JSON representation. Keep the schema versioned.
- **Open decision:** settle the exact command target field spelling (`service` and `client`; earlier drafts also mentioned `container`).

## Services and clients

- Services are long-lived containers managed by lifecycle commands.
- Clients use service-like configuration but are not started as long-lived containers by `apc start`.
- A custom command targeting a client creates a new container in the project pod for that invocation and removes it when the command ends, including failure. Never reuse or stop an already running client instance; use unique instance suffixes `_2`, `_3`, etc.
- `apc pull` fetches images for both services and clients.

## `apc.json`

On a config-bearing invocation, after successful validation and before running the requested command, atomically write `apc.json` beside `apc.toml`.

- Include resolved/normalized service definitions, ports, environment, certificate paths, download targets, and custom commands.
- On validation failure, leave an existing `apc.json` untouched; do not write stale or partial output.
- Write to a temporary file and rename it atomically.
- Treat it as generated output: ignore it in git and never edit by hand.
- Keep its schema stable, backward-compatible, documented, and versioned alongside TOML.
- Make it accessible to services, for example by mounting the config directory into the pod.
- Unit tests cover structure and atomic-write behavior.
- **Open decision:** define “config-bearing invocation,” including behavior for help/version, missing config, and commands that do not need config.
