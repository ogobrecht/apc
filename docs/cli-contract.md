# CLI contract

This document is the single source of truth for the public command surface. Commands are top-level; do not add command groups/subcommands unless this contract is explicitly changed.

## Commands

| Command | Purpose | Arguments and flags | Defined behavior |
| --- | --- | --- | --- |
| `apc` | Print help | `--help`, `--version` | Bare `apc` prints help; it does not launch the TUI. |
| `apc validate` | Validate the selected/discovered `apc.toml` | Root persistent `--config <path>` | Validate configuration before any Podman operation. |
| `apc start [service...]` | Start all configured services or only the named services | Root persistent `--config <path>` | If the project pod does not exist, create it implicitly, then start the requested services. No confirmation is required. |
| `apc stop [service...]` | Stop all configured services or only the named services | Root persistent `--config <path>` | Validate all supplied names before making Podman calls. No confirmation is required. |
| `apc restart [service...]` | Restart the whole pod or selected services | Root persistent `--config <path>` | With no service names, restart the whole pod, including the Services and infra. With names, restart only those services. Service dependencies are not modeled; services are responsible for reliable startup behavior. No confirmation is required. |
| `apc remove [service...]` | Remove the whole pod or selected service containers | Root persistent `--config <path>` | With no names, remove the whole pod. With names, remove only those services' containers. Remove containers/pod only; named volumes are not removed. Never remove unrelated resources. No confirmation is required. |
| `apc inspect [service...]` | Inspect all service containers or selected service containers | Root persistent `--config <path>`, `--pod` | By default inspect all service containers; names limit inspection to those services. `--pod` inspects only the pod and ignores service arguments. Print indented serialized JSON suitable for redirection. |
| `apc pull` | Fetch configured images and downloads | Root persistent `--config <path>` | Pull service and client images and process each configured download according to the [fetch, extraction, and recovery rules](implementation.md#downloads-and-pull). |
| `apc logs [service...]` | Display logs from all services or selected services | Root persistent `--config <path>`, `-f` / `--follow` | Prefix each line with a right-aligned `[service] \| ` and color the bracketed name on terminal streams. |
| `apc certs` | Create or refresh project certificates | Root persistent `--config <path>`, `--install` | Create the project CA and create or refresh configured 90-day Service leaves without requiring a project pod. Renew leaves with 30 days or less remaining. Report file changes and any Service reload needed. With `--install`, install the project root CA in the [supported current-user stores](implementation.md#initial-trust-store-scope) after generation succeeds. Report store results and skipped browsers or profiles. Exit nonzero on any required store failure and retain successful installs. |
| `apc dashboard` | Open an interactive dashboard for the configured pod | Root persistent `--config <path>` | Show Services, images, ports, certificates, Downloads, and custom commands with available observations from the shared service layer. Switch views with `Tab`/`Shift+Tab`, filter with `/`, select with arrows or `j`/`k`, inspect with `Enter`, and return or clear a filter with `Esc`. Refresh asynchronously with `r` and show loading, empty, error, and stale-data states. Press `?` for help or `q`/`Ctrl+C` to quit. Lifecycle actions remain CLI commands. |
| `apc <custom-name>` | Run a user-defined command from `[commands.<name>]` | Root persistent `--config <path>`; command args as configured | Custom names must not collide with built-in commands. They may run on the host, in a service, or in a configured client according to the config contract. |

`--config <path>` is a root persistent flag. It selects a specific configuration file, overrides discovery, and lets developers manage different pods from any working directory. The directory containing the resolved file is the config directory and the working directory for custom commands. Config-relative paths, project folders, and `apc.json` are based there. Help and version remain usable without a project config. See [configuration discovery](configuration.md#discovery).

`apc --version` does not discover or load project configuration or local state, even when they are invalid or corrupt.

## Custom command execution

For custom commands, APC recognizes root flags before the custom command name and passes every argument after the name literally to the command, including `--help` and `--`. Built-in commands retain Cobra flag behavior.

A Service invocation requires the configured Service to be running in the verified project pod. If the Service is unavailable, APC reports an error without starting it. APC streams stdin, stdout, and stderr and returns the command's exit status. It allocates a TTY when stdin and stdout are both terminals, in which case output shares the terminal stream. APC reports exec session cleanup failures on stderr and preserves an existing nonzero command exit status.

A Client invocation requires a running, verified project pod. APC attempts to remove the container created for that invocation when it ends, including failure or cancellation. If cleanup fails, APC reports the error on stderr and preserves an existing nonzero Client exit status. A successful Client execution followed by failed cleanup returns a nonzero status. See [Client invocation](implementation.md#client-invocation).

## Reserved command names

Custom-command names must match the entire pattern `^[a-z0-9_-]+$`, as defined in [configuration validation](configuration.md#validation-and-invariants).

Custom commands must not use any APC top-level command name: `validate`, `start`, `stop`, `restart`, `remove`, `inspect`, `pull`, `logs`, `certs`, or `dashboard`. Cobra's `help` and `completion` are also reserved. Reject these names during configuration validation.

## Lifecycle rules

- `start` and `stop` accept zero or more service names. With no names, they operate on all configured services. Validate every supplied name before making Podman calls and report unknown names clearly.
- `start` implicitly creates the project pod if it does not exist.
- `start` leaves an already-running selected service alone, starts its existing stopped container, and creates it if missing. `stop` treats an already-stopped or missing selected container as a successful no-op. Report each service's result.
- `restart` with no service names restarts the whole pod; with names, it restarts those services. Whole-pod restart refuses to proceed if the pod contains unrecognized containers. Service dependency ordering is outside the config model.
- `remove` with no names removes the pod; with names, it removes only the selected service containers. Whole-pod removal refuses to proceed if the pod contains unrecognized containers. It does not remove named volumes; developers can manage those directly with Podman. No confirmation is required.
- Named `restart` requires every selected container to exist; named `remove` treats a missing selected container as a successful no-op. Check all selected-container preconditions before making changes.
- Before operating on a named service container, verify that it has matching project and service ownership labels and belongs to the verified project pod. If a container occupies the expected name but fails either check, report the conflict before changing any selected service.
- Named `restart` starts an existing stopped container. If the pod is absent, `stop` succeeds as a no-op. Whole-pod `remove` succeeds as a no-op after checking for unresolved Client launches. Whole-pod `restart` fails and directs the user to `start` when the pod is absent.
- Whole-pod `restart` starts an existing stopped pod after preflight. If a verified inactive Client container remains in the pod, refuse before mutation and identify it so the user can remove it.
- After preflight succeeds, whole-pod `remove` stops and removes running Services in the verified pod. It may also remove verified inactive Client containers. Report backend errors and any partial result APC can verify.
- Whole-pod `restart` and `remove` require exclusive lifecycle access from preflight through the final mutation. While either command runs, do not use direct Podman commands or other tools outside the same APC lifecycle lock to change the project pod, replace it, or change its membership or workload state. APC serializes cooperating commands. Concurrent changes outside that lock can cause Podman to act on a replacement or a late member, or to leave partial changes.
- Before checking for running clients, whole-pod `restart` and `remove` wait for an in-progress APC client launch for the project to reach the running state or end. If a Client launch remains unresolved or an APC-created ephemeral Client is running, refuse to proceed and identify the Client. See [lifecycle coordination](implementation.md#lifecycle-coordination).
- When an existing pod or selected service container differs from the current configuration, `start` reports the drift and tells the user that explicit removal and recreation are needed.
- Compare effective APC-managed settings, including pod ports and configured labels, and service image reference, command, environment, and mounts; ignore unrelated runtime metadata. A newer image under the same reference alone does not trigger recreation.
- A changed configured image reference is drift even if the old and new references currently resolve to the same image.
- If Podman inspection cannot reliably verify an APC-managed setting, refuse to change the existing resource and explain which setting could not be verified. Resolve representation differences through compatibility testing.
- Drift diagnostics must not print configured or existing environment values. Avoid exposing credentials in command arguments or mount details; identify the affected setting without logging secrets.
- Before fetching prerequisites or changing service state, `start` checks the pod and every selected existing service container for ownership conflicts and configuration drift. This includes already-running services, which succeed as no-ops after passing these checks. If any check fails, leave all selected service states unchanged.
- After fetching missing downloads, check host mount sources for every selected service needing container creation or startup before changing any selected service state. This allows downloads to create required mount sources.
- APC serializes concurrent lifecycle operations for the same project from preflight through the final mutation. If a verified container disappears after preflight, report the failure for the affected service and leave any container that takes its name untouched.
- If a multi-service operation partially fails, leave completed operations in place, return failure, and report per-service results; do not automatically roll back.
- `inspect` emits indented JSON. `--pod` selects pod-only inspection and takes precedence over service arguments.
- Service inspection always emits a JSON array of Podman inspection objects, including for one service. Pod inspection emits one Podman inspection object; neither form adds an APC wrapper.
- Pod inspection validates the configuration before contacting Podman and verifies the pod's ownership labels against existing project state. It fails with a diagnostic on stderr if the pod is missing, ownership conflicts, or the required state is missing or invalid. Inspection leaves project state and Podman resources untouched. Collect inspection results before writing JSON so an inspection failure does not emit a partial JSON document.
- Starting checks selected service images and project downloads. It reuses existing extraction directories, even if the corresponding archive is missing, and uses an available archive to create a missing extraction. It does not refresh existing downloads or force image pulls. See the [download rules](implementation.md#downloads-and-pull) for details.
- `logs` defaults to all services and accepts zero or more service names. `-f` and `--follow` stream new output.
- Each log line has a right-aligned `[service]` followed by ` | ` and the message. Stdout and stderr use the same width, set by the longest Service name among the selected containers that exist. APC keeps messages on their original streams.
- APC detects terminals independently for stdout and stderr. On a terminal stream, only the bracketed name has a Service color. Each Service keeps its color across both streams and throughout snapshot and follow output. Colors are distinct until the palette is exhausted, then reused. Redirected streams keep the alignment and separator with no APC-generated color escapes.
- For `inspect` and `logs`, if an explicitly selected service container is missing, identify all missing selections and fail before emitting results. For implicit all-service requests, skip missing containers and report them on stderr; fail if none exist.
- If inspection or logging fails after starting, report the failed service on stderr and return a nonzero status. Logs already streamed may be partial.
- Container names use the pod-name prefix convention in [implementation requirements](implementation.md).

## Open decisions

- Determine which Podman inspection representations are equivalent for drift comparison on supported versions and platforms.
