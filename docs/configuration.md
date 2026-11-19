# Configuration and exported JSON

`apc.toml` is the human-readable, versioned project configuration. One file describes exactly one pod. Its containing directory is the config directory. Relative download destinations and certificate paths resolve from there.

## Discovery

- Search only the current working directory and its immediate (top-level) subdirectories for `apc.toml`.
- If more than one candidate is found, fail with all found paths and ask the user to keep exactly one.
- Do not recurse into subdirectories of those immediate subdirectories. Do not follow symlinks.
- Root persistent `--config <path>` selects any specific file and overrides discovery, allowing management of different pods from any working directory.
- The directory containing the selected `apc.toml` is the config directory, the working directory for custom commands, and the base for project-managed folders and config-relative paths.

## Schema version 1

This table is the v1 field inventory. Named entries use TOML tables keyed by their name: for example, `[services.db]` defines the service named `db`. The table key is the identity, so entries do not also have a `name` field. Fields not listed here are not part of the schema and must be rejected.

| TOML path | Type / shape | Required | Meaning and constraints |
| --- | --- | --- | --- |
| `version` | Integer | Yes | Must be `1`. |
| `[pod]` | Table | Yes | Settings for the single project pod. |
| `pod.name` | String | Yes | Pod name; used as the prefix for managed container names. Must match `^[a-z0-9_-]+$` and must not be `infra`. |
| `pod.labels` | String-to-string map | No | Pod labels. |
| `[services.<name>]` | Table | One or more | Long-lived service container definition; `<name>` is its unique, case-sensitive service name, must match `^[a-z_]+[a-z0-9_]*$`, and must not be `infra`. |
| `services.<name>.image` | String | Yes | Container image reference interpreted by Podman. |
| `services.<name>.command` | Array of strings | No | Executable and arguments, as shown in the example. |
| `services.<name>.environment` | Array of strings | No | Environment entries interpreted by Podman. The example uses `NAME=value`. Values must not be logged. |
| `services.<name>.ports` | Array of strings | No | Podman port mappings using `[hostIP:][hostPort:]containerPort[/protocol]`, for example `127.0.0.1:8080:80`. Host ports must be unique across all services and clients. |
| `services.<name>.volumes` | Array of strings | No | Volume/bind mount specifications. Sources starting with `/`, `.` or `..` are host paths; other sources are named volumes. Relative host paths resolve from the config directory. |
| `[clients.<name>]` | Table | Optional | On-demand container definition; `<name>` is its unique, case-sensitive client name, must match `^[a-z_]+[a-z0-9_]*$`, and must not be `infra`. Uses the same fields as a service unless otherwise specified. |
| `clients.<name>.image` | String | Yes | Container image reference interpreted by Podman. |
| `clients.<name>` other fields | Same as `services.<name>` | No | Service-like configuration. |
| `[downloads.<name>]` | Table | Optional | Download definition; `<name>` is its unique download name. |
| `downloads.<name>.source` | String | Yes | URL or local path. Validate URL syntax and scheme. |
| `downloads.<name>.target` | String | Yes | Download destination, resolved relative to the config directory. |
| `downloads.<name>.extract_to` | String | No | Optional archive extraction destination, resolved relative to the config directory. |
| `downloads.<name>.fetch_always` | Boolean | No; defaults to `false` | When `true`, fetch the source on every `apc pull`, replacing the existing download target. |
| `[certificates.<service-name>]` | Table | Optional | Leaf certificate definition keyed by its associated service name; see [implementation requirements](implementation.md#certificates). |
| `certificates.<service-name>.san` | Array of strings | No; default includes `localhost` and service name | Additional subject alternative names. |
| `certificates.<service-name>.cert_path` | String | No; defaults to `certificates/leaf-<service-name>.crt` | Leaf certificate output path, relative to the config directory when not absolute. |
| `certificates.<service-name>.key_path` | String | No; defaults to `certificates/leaf-<service-name>.key` | Leaf private-key output path, relative to the config directory when not absolute. |
| `[commands.<name>]` | Table | Optional | User-defined top-level `apc` command; `<name>` must match `^[a-z0-9_-]+$` and must not be a [reserved command name](cli-contract.md#reserved-command-names). |
| `commands.<name>.command` | Array of strings | Yes | Executable and arguments. |
| `commands.<name>.service` | String | No | Run inside this configured service. Mutually exclusive with `client`. |
| `commands.<name>.client` | String | No | Run using this configured client. Mutually exclusive with `service`. |

Example:

```toml
version = 1

[pod]
name = "apex-playground"

[pod.labels]
"environment" = "development"
"com.example.project" = "my-project"

# Oracle AI Database Free: https://www.oracle.com/database/free/
[services.db]
ports = [ "1521:1521" ]
environment = [ "ORACLE_PWD=oracle" ]
volumes = [
    "oracle-free-data:/opt/oracle/oradata",
    "..:/workdir",
    "./scripts/db/startup:/opt/oracle/scripts/startup" ]
image = "container-registry.oracle.com/database/free:latest"

# Oracle REST Data Services (ORDS): https://www.oracle.com/database/technologies/appdev/rest.html
[services.ords]
ports = [ "8080:8080", "8443:8443" ]
environment = [
    "DBHOST=localhost",
    "DBPORT=1521",
    "DBSERVICENAME=freepdb1",
    "ORACLE_PWD=oracle",
    "APEX_PWD=apex",
    "DEBUG=false",
    "FORCE_SECURE=true" ]
volumes = [
    "./config/ords:/etc/ords/config",
    "./apex:/opt/oracle/apex" ]
image = "container-registry.oracle.com/database/ords:latest"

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
volumes = [ "./config/dex/config.yaml:/etc/dex/config.yaml:Z" ]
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
client = "sqlcl"

[commands.sqlplus]
command = ["sqlplus", "-S"]
service = "db"
```

## Validation and invariants

- Validate TOML and schema before any Podman call. Reject unknown keys/fields with precise errors, including line information where available.
- Match the entire name: pod and custom-command names must match `^[a-z0-9_-]+$`; service and client names must match `^[a-z_]+[a-z0-9_]*$`. Reject names that do not match, including empty names, uppercase letters, and spaces.
- TOML table keys provide unique names within each section. Names and references are case-sensitive. Service and client names must also be unique across both sections because they share the managed container-name namespace: both would otherwise produce the same `<pod-name>-<entry-name>` container name. Allowing them to share a key would require role-qualified container names, which are not part of the current naming convention.
- Reserve `infra`: reject it as `pod.name`, a service name, or a client name. The infra container uses this suffix in the managed container naming convention.
- Validate custom command targets; at most one target may be selected. A service target must exist in services; a client target must exist in clients. Reject custom command names matching any APC top-level command or Cobra's `help` and `completion`; see the [reserved command names](cli-contract.md#reserved-command-names).
- Validate port mappings and volume path syntax before execution.
- For service and client images, require a string. For environment entries, require an array of strings. Pass the strings through as configured and let Podman interpret them.
- Validate download URL syntax and supported schemes without contacting the remote host. Report reachability and HTTP errors when fetching the source.
- Validate configured certificate SANs before execution using the syntax for each supported SAN type. See [Open decisions](#open-decisions) for the supported forms and the generated service-name SAN.
- Host ports must be unique across all configured services and clients. Reject duplicate host ports during validation, before any Podman call.
- Combine the port mappings from all configured services and clients and publish the combined list on the pod during pod creation.
- Interpret volume sources starting with `/`, `.` or `..` as host paths and all other sources as named volumes. Resolve relative host paths against the config directory; preserve named-volume names. For example, `./apex:/opt/oracle/apex` binds the local `apex` directory, while `oracle-free-data:/opt/oracle/oradata` uses a named volume.
- Do not silently ignore invalid config or mutate `apc.toml` unless a command is explicitly designed to do so.
- Document fields, defaults, validation, and JSON representation. Keep the schema versioned.

## Services and clients

- Services are long-lived containers managed by lifecycle commands.
- Clients use service-like configuration but are not started as long-lived containers by `apc start`.
- A custom command targeting a client creates a new container in the project pod for that invocation and removes it when the command ends, including failure. Use the first available name in the sequence `<pod-name>-<client-name>`, `<pod-name>-<client-name>-2`, `<pod-name>-<client-name>-3`, and so on. Existing containers keep their names and state. See [container naming](implementation.md#pod-and-container-names) for the runtime checks.
- `apc pull` fetches images for both services and clients.

## `apc.json`

Whenever APC successfully parses and validates a config, writing `apc.json` beside `apc.toml` is the final step of config loading. Only after this write does APC run the requested command. This includes help, which loads config to discover custom commands. Commands that do not need config do not need to write `apc.json`.

- For the first version, export the parsed TOML data as-is to JSON. Decode TOML with `github.com/pelletier/go-toml/v2` and serialize the resulting data with Go's standard-library `encoding/json`; `go-toml/v2` does not provide a JSON encoder.
- Preserve the TOML field names, values, and structure, including `version = 1` as JSON `"version": 1`. Do not introduce a separate export version or metadata wrapper.
- Represent named TOML sections as JSON objects keyed by their TOML table keys: `services`, `clients`, `downloads`, `certificates`, and `commands`. The object key is the entry identity; values do not need a duplicate `name` field.
- Keep ports, volumes, and paths as configured strings, including relative paths. Do not normalize values, resolve paths, or insert runtime defaults into the export. Absent fields remain absent; explicitly empty arrays and tables remain empty JSON arrays and objects. Preserve array order; JSON object key order is not part of the contract.
- Export environment values unchanged, without redaction or content-specific handling. Use ordinary generated-file permissions subject to the platform's normal file-creation rules; no special secret-specific permission policy is required. APC is for local development and easy prototyping, not production use.
- On validation failure, leave an existing `apc.json` untouched; do not write stale or partial output.
- Write to a temporary file and rename it atomically.
- Treat it as generated output: ignore it in git and never edit by hand.
- The initial export mirrors the TOML configuration schema. Refine the export format later based on practical use rather than defining a separate normalized schema now.
- Developers may explicitly configure a volume mount for `apc.json` or its containing directory if containers need it. APC does not automatically mount the export.
- Unit tests cover structure and atomic-write behavior.

## Help and configuration errors

- Help parses the config so it can include configured custom commands.
- If help successfully parses and validates the config, config loading writes `apc.json` before help is rendered.
- If parsing fails while generating help, still show all built-in commands. Make clear that parsing failed and custom commands are therefore unknown and cannot be listed.
- Commands that do not need project configuration, such as version output, remain usable without a config file.

## Open decisions

- Download URL syntax. Choose supported schemes and how to distinguish URLs from local paths, including Windows drive paths. Define the components each supported scheme requires. For HTTP and HTTPS, an absolute URL with a hostname or IP address is the proposed minimum.
- Local download source checks. Decide whether `apc validate` must verify that a local source exists or whether existence and readability are checked only when APC needs to fetch it. The latter allows an existing download target to be used after its source has been removed. Specify how relative source paths resolve in the [download contract](implementation.md#open-decisions).
- Other filesystem checks. Decide whether configuration validation checks that host bind-mount sources exist. Define which checks apply to download targets, extraction destinations, and certificate outputs, which may be created later.
- Certificate SAN types. Choose which forms APC accepts. Plain DNS hostnames (including `localhost`) and bare IPv4/IPv6 addresses are the proposed starting point. Decide whether to accept wildcard DNS names, a trailing DNS dot, or Unicode names converted to ASCII. See [RFC 5280, section 4.2.1.6](https://www.rfc-editor.org/rfc/rfc5280.html#section-4.2.1.6) and [RFC 9525, section 6.3](https://www.rfc-editor.org/rfc/rfc9525.html#section-6.3).
- Generated service-name SAN. Service names such as `my_db` are valid config keys but contain characters outside the DNS hostname syntax. Decide whether to omit that automatic SAN for such services or require a valid DNS name for certificates associated with them.
