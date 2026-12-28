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
| `apc certificates` | Create or refresh project certificates | Root persistent `--config <path>` | Create the project CA and create or refresh configured 90-day Service leaves without requiring a project pod. Accept no positional arguments. Renew leaves with 30 days or less remaining. Report file changes and any Service reload needed. See [local HTTPS trust](certificate-trust.md) for installing the public root. |
| `apc dashboard` | Open an interactive dashboard for the configured pod | Root persistent `--config <path>` | Show Services, images, ports, certificates, Downloads, and custom commands with available observations from the shared service layer. Switch views with `Tab`/`Shift+Tab`, filter with `/`, and select with arrows or `j`/`k`. The bottom preview follows the selection. Scroll it with `PgUp`/`PgDn`. Press `Esc` to clear a filter. Use `apc inspect` for full Service inspection JSON. Refresh observations asynchronously with `r` and show loading, empty, error, and stale-data states. Press `?` for help or `q` to quit. While editing a filter, apply it with `Enter` or cancel with `Esc` to resume shortcuts. `Ctrl+C` quits in any mode. See the [dashboard views and keys](implementation.md#tui). |
| `apc <custom-name>` | Run a user-defined command from `[[commands]]` | Root persistent `--config <path>`, followed by the command name and its arguments | Use the expanded command name. Commands may run on the host, in a service, or in a configured client according to the config contract. |

`--config <path>` is a root persistent flag. It selects a specific configuration file, overrides discovery, and lets developers manage different pods from any working directory. The directory containing the resolved file is the config directory and the working directory for custom commands. Config-relative paths, project folders, and `.apc/config.json` are based there. Help and version remain usable without a project config. See [configuration discovery](configuration.md#discovery).

`apc --version` prints `apc version <version>` with the [APC CLI version](versioning.md) built into the executable. It does not discover or load project configuration or local state, even when they are invalid or corrupt.

When command output includes a configured value, APC displays it without automatic masking. Lifecycle results show the actual pod or Service name. See the [local development safety rules](implementation.md#safety).

## Custom command execution

For custom commands, APC recognizes root flags before the custom command name and passes every argument after the name literally to the command, including `--help` and `--`. Built-in commands retain Cobra flag behavior.

In a shell, quote a value containing spaces, as in `apc pdb-create 'my pdb'`. The shell consumes the quote marks and passes `my pdb` as one argument. APC preserves that argument boundary and performs no additional shell expansion.

Run `apc help <custom-name>` with the expanded name to see usage with the configured argument labels and the expanded `description`. Detailed help trims leading and trailing line breaks and preserves line breaks within the description. Commands with a missing or blank description show usage alone. When `arguments` is omitted or empty, usage shows `[args...]`.

Root help lists configured commands by expanded name and aligns the first nonblank line of each description in a column sized to the longest configured name. It appends any argument labels to the description with `: `, or shows them alongside the command name when the description is blank. See the [TOML example](configuration.md#schema-version-1).

APC checks that the number of arguments after the custom command name covers the number of required labels. Every supplied argument counts, including an empty string or a flag-like value. If any required positions are missing, APC prints the missing labels and the command's usage on stderr and exits with status 1 before invoking the target. The target handles argument values, flags, and any extra arguments.

A Service invocation requires the configured Service to be running in the verified project pod. If the Service is unavailable, APC reports an error without starting it. APC streams stdin, stdout, and stderr and returns the command's exit status. It allocates a TTY when stdin and stdout are both terminals, in which case output shares the terminal stream. APC reports exec session cleanup failures on stderr and preserves an existing nonzero command exit status.

A Client invocation requires a running, verified project pod. APC attempts to remove the container created for that invocation when it ends, including failure or cancellation. If cleanup fails, APC reports the error on stderr and preserves an existing nonzero Client exit status. A successful Client execution followed by failed cleanup returns a nonzero status. See [Client invocation](implementation.md#client-invocation).

## Reserved command names

Custom command names must match the entire pattern `^[a-z0-9]+[a-z0-9_-]+$`, as defined in [configuration validation](configuration.md#validation-and-invariants).

Custom commands must not use any APC top-level command name: `validate`, `start`, `stop`, `restart`, `remove`, `inspect`, `pull`, `logs`, `certificates`, or `dashboard`. Cobra's `help` and `completion` are also reserved. Reject these names during configuration validation.

## Lifecycle rules

- `start` and `stop` accept zero or more service names. With no names, they operate on all configured services. Validate every supplied name before making Podman calls and report unknown names clearly.
- `start` implicitly creates the project pod if it does not exist.
- `start` leaves an already-running selected service alone, starts its existing stopped container, and creates it if missing. `stop` treats an already-stopped or missing selected container as a successful no-op. Report each service's result.
- Select the project pod by the configured `pod.name` in the selected Podman store. Require `managed_by=apc` on an existing pod. Configuration directories with the same pod name can target the same pod.
- Select each named Service by its expected container name and membership in the project pod. Report a name or membership conflict before changing any selected Service. Validate the full selection before mutating any container.
- `restart` with no Service names restarts the whole pod, including manually added containers. It starts an existing stopped pod and reports a missing pod with a suggestion to run `apc start`. Named restart requires every selected container to exist and starts an existing stopped container. Service dependency ordering is outside the config model.
- `remove` with no Service names removes the whole pod, including manually added containers and active or leftover Clients. It succeeds as a no-op if the pod is absent. With names it removes only the selected Service containers and treats a missing selected container as a no-op. Removal preserves named volumes and requires no confirmation.
- Whole-pod restart and removal take the pod lifecycle lock. While either command runs, avoid changing pod membership or workload state directly with Podman. Concurrent changes outside that lock can cause Podman to act on a replacement or late member, or leave partial changes.
- Whole-pod restart refuses while a Client launch in the selected store remains unresolved or while a recognized Client container remains in the pod. Whole-pod removal proceeds and preserves pending Client launch records for later reconciliation. See [lifecycle coordination](implementation.md#lifecycle-coordination).
- When an existing pod or selected Service container differs from the current configuration, `start` reports the drift and tells the user that explicit removal and recreation are needed.
- Compare effective APC-managed settings, including pod ports and configured labels, and Service image reference, command, environment, and mounts. Ignore unrelated runtime metadata. A newer image under the same reference alone does not trigger recreation.
- A changed configured image reference is drift even if the old and new references currently resolve to the same image.
- If Podman inspection cannot reliably verify a configuration setting, warn and continue. Required resource identity, membership, and runtime state checks still apply. Resolve representation differences through compatibility testing.
- Drift diagnostics must not print configured or existing environment values. Avoid exposing credentials in command arguments or mount details; identify the affected setting without logging secrets.
- Before fetching prerequisites or changing service state, `start` checks the pod and every selected existing service container for selection conflicts and configuration drift. This includes already-running services, which succeed as no-ops after passing these checks. If any check fails, leave all selected service states unchanged.
- After fetching missing downloads and preparing configured certificates, check host mount sources for every selected service needing container creation or startup before changing any selected service state. This allows downloads to create required mount sources.
- APC serializes concurrent lifecycle operations for the same project from preflight through the final mutation. If a verified container disappears after preflight, report the failure for the affected service and leave any container that takes its name untouched.
- If a multi-service operation partially fails, leave completed operations in place, return failure, and report per-service results; do not automatically roll back.
- `inspect` emits indented JSON. `--pod` selects pod-only inspection and takes precedence over service arguments.
- Service inspection always emits a JSON array of Podman inspection objects, including for one service. Pod inspection emits one Podman inspection object; neither form adds an APC wrapper.
- Pod inspection validates the configuration before contacting Podman and selects the named pod with `managed_by=apc`. It fails with a diagnostic on stderr if the pod is missing or conflicts with that selection rule. Inspection leaves project state and Podman resources untouched. Collect inspection results before writing JSON so an inspection failure does not emit a partial JSON document.
- Starting checks selected service images and project downloads. It reuses existing extraction directories, even if the corresponding archive is missing, and uses an available archive to create a missing extraction. It does not refresh existing downloads or force image pulls. See the [download rules](implementation.md#downloads-and-pull) for details.
- `logs` defaults to all services and accepts zero or more service names. `-f` and `--follow` stream new output. Ctrl+C ends follow mode quietly with exit status 0.
- Each log line has a right-aligned `[service]` followed by ` | ` and the message. Stdout and stderr use the same width, set by the longest Service name among the selected containers that exist. APC keeps messages on their original streams.
- APC detects terminals independently for stdout and stderr. On a terminal stream, only the bracketed name has a Service color. Each Service keeps its color across both streams and throughout snapshot and follow output. Colors are distinct until the palette is exhausted, then reused. Redirected streams keep the alignment and separator with no APC-generated color escapes.
- For `inspect` and `logs`, if an explicitly selected service container is missing, identify all missing selections and fail before emitting results. For implicit all-service requests, skip missing containers and report them on stderr; fail if none exist.
- If inspection or logging fails after starting, report the failed service on stderr and return a nonzero status. Logs already streamed may be partial.
- Container names use the pod-name prefix convention in [implementation requirements](implementation.md).

## Open decisions

- Determine which Podman inspection representations are equivalent for drift comparison on supported versions and platforms.
