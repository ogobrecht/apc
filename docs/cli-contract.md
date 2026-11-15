# CLI contract

This document is the single source of truth for the public command surface. Commands are top-level; do not add command groups/subcommands unless this contract is explicitly changed.

## Commands

| Command | Purpose | Arguments and flags | Defined behavior |
|---|---|---|---|
| `apc` | Show help / launch the dashboard | `--help`, `--version`; dashboard startup behavior is an open decision | The CLI is named `apc`. |
| `apc validate` | Validate the selected/discovered `apc.toml` | `--config <path>` | Validate configuration before any Podman operation. |
| `apc start [service...]` | Start all configured services or only the named services | `--config <path>`; confirmation behavior is an open decision | If the project pod does not exist, create it implicitly, then start the requested services. |
| `apc stop [service...]` | Stop all configured services or only the named services | `--config <path>`; confirmation behavior is an open decision | Validate all supplied names before making Podman calls. |
| `apc restart [service...]` | Restart services | `--config <path>`; confirmation behavior is an open decision | Target and ordering semantics are open decisions. |
| `apc remove` | Remove the project pod | `--config <path>`; confirmation behavior is an open decision | Must not remove unrelated resources. |
| `apc inspect [service...]` | Inspect the project pod and/or configured services | `--config <path>` | Exact output and argument semantics are open decisions. |
| `apc pull` | Fetch configured images and downloads | `--config <path>` | Pull service and client images and fetch all configured downloads. |
| `apc logs [service...]` | Display logs from all services or selected services | `--config <path>`, `-f` / `--follow` | Prefix each line with service name; color prefixes only for terminal output. |
| `apc certs` | Manage/show project certificates | `--config <path>`, `--install` | The only certificate command. `--install` installs the pod root CA in the OS trust store. Exact behavior without `--install` is an open decision. |
| `apc <custom-name>` | Run a user-defined command from `[[commands]]` | Defined by the config | Custom names must not collide with built-in commands. They may run on the host, in a service, or in a configured client according to the config contract. |

`--config <path>` explicitly selects one config file and overrides discovery. Whether it is a persistent root flag available to every command or only accepted on config-dependent commands is an open decision; help/version should remain usable without a project config.

## Lifecycle rules

- `start` and `stop` accept zero or more service names. With no names, they operate on all configured services. Validate every supplied name before making Podman calls and report unknown names clearly.
- `start` implicitly creates the project pod if it does not exist.
- Starting checks for required images and downloads and invokes the same pull behavior as `pull` when resources are missing. See [implementation requirements](implementation.md) for details.
- `logs` defaults to all services and accepts zero or more service names. `-f` and `--follow` stream new output.
- Container names use the pod-name prefix convention in [implementation requirements](implementation.md).

## Open decisions

- Does bare `apc` launch the TUI, or only print help?
- Should `apc inspect` accept no arguments, service names, or both? What output format does it use?
- What are restart semantics, including dependencies and selected services?
- What confirmation flags/prompts apply to create, start, stop, restart, and remove, especially in non-interactive mode?
- What does `apc certs` do without `--install` (for example, print the CA path, generate certificates, or show status)?
- Is `--config` a root persistent flag or a command-local flag?
