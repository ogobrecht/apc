# CLI contract

This document is the single source of truth for the public command surface. Commands are top-level; do not add command groups/subcommands unless this contract is explicitly changed.

## Commands

| Command | Purpose | Arguments and flags | Defined behavior |
| --- | --- | --- | --- |
| `apc` | Print help | `--help`, `--version` | Bare `apc` prints help; it does not launch the TUI. |
| `apc validate` | Validate the selected/discovered `apc.toml` | Root persistent `--config <path>` | Validate configuration before any Podman operation. |
| `apc start [service...]` | Start all configured services or only the named services | Root persistent `--config <path>` | If the project pod does not exist, create it implicitly, then start the requested services. No confirmation is required. |
| `apc stop [service...]` | Stop all configured services or only the named services | Root persistent `--config <path>` | Validate all supplied names before making Podman calls. No confirmation is required. |
| `apc restart [service...]` | Restart the whole pod or selected services | Root persistent `--config <path>` | With no service names, restart the whole pod, including all containers. With names, restart only those services. Service dependencies are not modeled; services are responsible for reliable startup behavior. No confirmation is required. |
| `apc remove [service...]` | Remove the whole pod or selected service containers | Root persistent `--config <path>` | With no names, remove the whole pod. With names, remove only those services' containers. Remove containers/pod only; named volumes are not removed. Never remove unrelated resources. No confirmation is required. |
| `apc inspect [service...]` | Inspect all service containers or selected service containers | Root persistent `--config <path>`, `--pod` | By default inspect all service containers; names limit inspection to those services. `--pod` inspects only the pod and ignores service arguments. Print indented serialized JSON suitable for redirection. |
| `apc pull` | Fetch configured images and downloads | Root persistent `--config <path>` | Pull service and client images and fetch all configured downloads. |
| `apc logs [service...]` | Display logs from all services or selected services | Root persistent `--config <path>`, `-f` / `--follow` | Prefix each line with service name; color prefixes only for terminal output. |
| `apc certs` | Create or refresh project certificates | Root persistent `--config <path>`, `--install` | First create missing certificates and recreate certificates when config changes. If `--install` is set, install the root CA into the OS trust store only after certificate generation succeeds. Clearly report generation or installation errors. |
| `apc dashboard` | Open an interactive dashboard for the configured pod | Root persistent `--config <path>` | Show the pod's configured details and current runtime state, including services/containers, images, ports, certificates, downloads, and custom commands. Load state through the shared service layer. Support refresh (`r`), filtering, selection, help (`?`), navigation (arrows or `j`/`k`), and inspecting the selected service (`Enter`); quit with `q` or `Ctrl+C`. Keep Podman work asynchronous and show loading, empty, error, and stale-data states. The dashboard is for viewing and inspection; lifecycle actions remain CLI commands. |
| `apc <custom-name>` | Run a user-defined command from `[commands.<name>]` | Root persistent `--config <path>`; command args as configured | Custom names must not collide with built-in commands. They may run on the host, in a service, or in a configured client according to the config contract. |

`--config <path>` is a root persistent flag. It selects any specific `apc.toml`, overrides discovery, and lets developers manage different pods from any working directory. The directory containing that config is the config directory and is the working directory for custom commands; config-relative paths and project folders are also based there. Help and version remain usable without a project config.

## Lifecycle rules

- `start` and `stop` accept zero or more service names. With no names, they operate on all configured services. Validate every supplied name before making Podman calls and report unknown names clearly.
- `start` implicitly creates the project pod if it does not exist.
- `restart` with no service names restarts the whole pod; with names, it restarts those services. Service dependency ordering is outside the config model.
- `remove` with no names removes the pod; with names, it removes only the selected service containers. It does not remove named volumes; developers can manage those directly with Podman. No confirmation is required.
- `inspect` emits indented JSON. `--pod` selects pod-only inspection and takes precedence over service arguments.
- Starting checks for required images and downloads and invokes the same pull behavior as `pull` when resources are missing. See [implementation requirements](implementation.md) for details.
- `logs` defaults to all services and accepts zero or more service names. `-f` and `--follow` stream new output.
- Container names use the pod-name prefix convention in [implementation requirements](implementation.md).
