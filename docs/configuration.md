# Configuration and exported JSON

`apc.toml` is the human-readable, versioned project configuration. One file describes exactly one pod. Its containing directory is the config directory; relative download and certificate paths resolve from there.

## Discovery

- Search only the current working directory and its immediate (top-level) subdirectories for `apc.toml`.
- If more than one candidate is found, fail with all found paths and ask the user to keep exactly one.
- Do not recurse into subdirectories of those immediate subdirectories. Do not follow symlinks.
- Root persistent `--config <path>` selects any specific file and overrides discovery, allowing management of different pods from any working directory.
- The directory containing the selected `apc.toml` is the config directory, the working directory for custom commands, and the base for relative paths and project-managed folders.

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
name = "DB" # https://www.oracle.com/database/free/
image = "container-registry.oracle.com/database/free:latest"
ports = [ "1521:1521" ]
environment = [ "ORACLE_PWD=oracle" ]
volumes = [ "..:/workdir", "scripts/db/startup:/opt/oracle/scripts/startup" ]

[[services]]
name = "ORDS" # https://www.oracle.com/database/technologies/appdev/rest.html
image = "container-registry.oracle.com/database/ords:latest"
ports = [ "8080:8080", "8443:8443" ]
environment = [
    "DBHOST=localhost",
    "DBPORT=1521",
    "DBSERVICENAME=freepdb1",
    "ORACLE_PWD=oracle",
    "APEX_PWD=apex",
    "DEBUG=false",
    "FORCE_SECURE=true"
]
volumes = [ "config/ords:/etc/ords/config", "apex:/opt/oracle/apex" ]

[[services]]
name = "MailDev" # https://github.com/maildev/maildev
ports = [ "1080:1080", "1025:1025" ]
image = "docker.io/maildev/maildev:latest"

[[services]]
name = "GLAuth" # https://github.com/glauth/glauth
ports = [ "8389:8389", "8636:8636" ]
image = "docker.io/glauth/glauth:latest"

[[services]]
name = "Dex" # https://github.com/dexidp/dex
ports = [ "5556:5556" ]
image = "ghcr.io/dexidp/dex:latest"

[[clients]]
name = "SQLcl"
image = "container-registry.oracle.com/database/sqlcl:latest"
volumes = [ "..:/workdir" ]

[[downloads]]
name = "Oracle APEX"
source = "https://download.oracle.com/otn_software/apex/apex-latest.zip"
target = "downloads/apex-latest.zip"
extract_to = "apex"

[[certificates]]
name = "ORDS"
san = [ "localhost", "ords.localhost" ]
cert_path = "config/ords/ssl/cert.crt"
key_path = "config/ords/ssl/key.key"

[[commands]]
name = "sql"
command = ["sql", "-S"]
client = "SQLcl"

[[commands]]
name = "sqlplus"
command = ["sqlplus", "-S"]
service = "DB"
```

## Validation and invariants

- Validate TOML and schema before any Podman call. Reject unknown keys/fields with precise errors, including line information where available.
- Require unique service, client, download, certificate, and command names. Service and client names must not conflict.
- Validate custom command targets; at most one target may be selected. A service target must exist in services; a client target must exist in clients. Custom command names must not collide with built-ins.
- Validate port mappings, image references, volume paths, environment syntax, download sources, and certificate SANs before execution.
- Do not silently ignore invalid config or mutate `apc.toml` unless a command is explicitly designed to do so.
- Document fields, defaults, validation, and JSON representation. Keep the schema versioned.

## Services and clients

- Services are long-lived containers managed by lifecycle commands.
- Clients use service-like configuration but are not started as long-lived containers by `apc start`.
- A custom command targeting a client creates a new container in the project pod for that invocation and removes it when the command ends, including failure. Never reuse or stop an already running client instance; use unique instance suffixes `_2`, `_3`, etc.
- `apc pull` fetches images for both services and clients.

## `apc.json`

Commands that need the project config write `apc.json` beside `apc.toml` after successful parsing and validation, before running the requested command. Commands that do not need config do not need to write `apc.json`.

- Include resolved/normalized service definitions, ports, environment, certificate paths, download targets, and custom commands.
- On validation failure, leave an existing `apc.json` untouched; do not write stale or partial output.
- Write to a temporary file and rename it atomically.
- Treat it as generated output: ignore it in git and never edit by hand.
- Keep its schema stable, backward-compatible, documented, and versioned alongside TOML.
- Make it accessible to services, for example by mounting the config directory into the pod.
- Unit tests cover structure and atomic-write behavior.

## Help and configuration errors

- Help parses the config so it can include configured custom commands.
- If parsing fails while generating help, still show all built-in commands. Make clear that parsing failed and custom commands are therefore unknown and cannot be listed.
- Commands that do not need project configuration, such as version output, remain usable without a config file.
