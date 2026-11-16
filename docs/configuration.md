# Configuration and exported JSON

`apc.toml` is the human-readable, versioned project configuration. One file describes exactly one pod. Its containing directory is the config directory; relative download and certificate paths resolve from there.

## Discovery

- Search only the current working directory and its immediate (top-level) subdirectories for `apc.toml`.
- If more than one candidate is found, fail with all found paths and ask the user to keep exactly one.
- Do not recurse into subdirectories of those immediate subdirectories. Do not follow symlinks.
- Root persistent `--config <path>` selects any specific file and overrides discovery, allowing management of different pods from any working directory.
- The directory containing the selected `apc.toml` is the config directory, the working directory for custom commands, and the base for relative paths and project-managed folders.

## Schema version 1

This table is the v1 field inventory. Fields not listed here are not part of the schema and must be rejected. `TBD` marks details that need a decision before strict validation is considered complete; do not infer them from a field name.

| TOML path | Type / shape | Required | Meaning and constraints |
| --- | --- | --- | --- |
| `version` | Integer | Yes | Must be `1`. |
| `[pod]` | Table | Yes | Settings for the single project pod. |
| `pod.name` | String | Yes | Pod name; used as the prefix for managed container names. |
| `pod.labels` | String-to-string map | No | Pod labels. |
| `[[services]]` | Array of tables | Yes | Long-lived service container definitions. |
| `services[].name` | String | Yes | Unique service name. |
| `services[].image` | String | Yes | Container image reference. |
| `services[].command` | Array of strings | No | Executable and arguments, as shown in the example. |
| `services[].environment` | Array of `NAME=value` strings | No | Environment variables; values must not be logged. |
| `services[].ports` | Array of strings | No | Port mappings such as `8080:80`. |
| `services[].volumes` | Array of strings | No | Volume/bind mount specifications. |
| `[[clients]]` | Array of tables | No | On-demand container definitions; use the same fields as services unless otherwise specified. |
| `clients[].name` | String | Yes | Unique client name; must not conflict with a service name. |
| `clients[].image` | String | Yes | Container image reference. |
| `clients[]` other fields | Same as `services[]` | No | Service-like configuration. |
| `[[downloads]]` | Array of tables | No | Files fetched by `apc pull`. |
| `downloads[].name` | String | Yes | Unique download name. |
| `downloads[].source` | String | Yes | URL or local path; supported URL schemes are validated. |
| `downloads[].target` | String | Yes | Download destination, resolved relative to the config directory. |
| `downloads[].extract_to` | String | No | Optional archive extraction destination, resolved relative to the config directory. |
| `[[certificates]]` | Array of tables | No | Leaf certificate definitions; see [implementation requirements](implementation.md#certificates). |
| `certificates[].name` | String | Yes | Unique certificate name; identifies its associated service. |
| `certificates[].san` | Array of strings | No; default includes `localhost` and the service name | Additional subject alternative names. |
| `certificates[].cert_path` | String | No | Leaf certificate output path, relative to the config directory when not absolute. |
| `certificates[].key_path` | String | No | Leaf private-key output path, relative to the config directory when not absolute. |
| `[[commands]]` | Array of tables | No | User-defined top-level `apc` commands. |
| `commands[].name` | String | Yes | Unique command name; must not collide with built-ins. |
| `commands[].command` | Array of strings | Yes | Executable and arguments. |
| `commands[].service` | String | No | Run inside this configured service. Mutually exclusive with `client`. |
| `commands[].client` | String | No | Run using this configured client. Mutually exclusive with `service`. |

Example:

```toml
version = 1

[pod]
name = "my-project"

[pod.labels]
"com.example.project" = "my-app"
"environment" = "development"

# Oracle AI Database Free: https://www.oracle.com/database/free/
[services.db]
image = "container-registry.oracle.com/database/free:latest"
ports = [ "1521:1521" ]
environment = [ "ORACLE_PWD=oracle" ]
volumes = [ "..:/workdir", "scripts/db/startup:/opt/oracle/scripts/startup" ]

# Oracle REST Data Services (ORDS): https://www.oracle.com/database/technologies/appdev/rest.html
[services.ords]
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

# MailDev: https://github.com/maildev/maildev
[services.maildev]
ports = [ "1080:1080", "1025:1025" ]
image = "docker.io/maildev/maildev:latest"

# GLAuth: https://github.com/glauth/glauth
[services.glauth]
ports = [ "8389:8389", "8636:8636" ]
image = "docker.io/glauth/glauth:latest"

# Dex: https://github.com/dexidp/dex
[services.dex]
ports = [ "5556:5556" ]
volumes = [ "config/dex/config.yaml:/etc/dex/config.yaml:Z" ]
image = "ghcr.io/dexidp/dex:latest"
command = [ "dex", "serve", "/etc/dex/config.yaml" ]

# Oracle SQLcl: https://www.oracle.com/database/sqldeveloper/technologies/sqlcl/
[clients.sqlcl]
volumes = [ "..:/workdir" ]
image = "container-registry.oracle.com/database/sqlcl:latest"

# Oracle APEX: https://www.oracle.com/tools/downloads/apex-downloads/
[downloads.apex]
source = "https://download.oracle.com/otn_software/apex/apex-latest.zip"
target = "downloads/apex-latest.zip"
extract_to = "apex"

[certificates.ords]
san = [ "localhost", "ords.localhost" ]
cert_path = "config/ords/ssl/cert.crt"
key_path = "config/ords/ssl/key.key"

[commands.sql]
command = ["sql", "-S"]
client = "SQLcl"

[commands.sqlplus]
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
