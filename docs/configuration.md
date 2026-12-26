# Configuration and exported JSON

`apc.toml` is the default filename for the human-readable, versioned project configuration. One file describes exactly one pod. The config directory contains the resolved configuration file and is the base for relative download and certificate paths.

## Discovery

- Search only the current working directory and its immediate (top-level) subdirectories for `apc.toml`.
- If more than one candidate is found, fail with all found paths before loading any candidate and ask the user to keep exactly one.
- Automatic discovery skips symlinks and the reserved `.apc/` directory, and stops at immediate subdirectories.
- Root persistent `--config <path>` selects a specific file and overrides discovery. If the explicit path contains a symlink, resolve it to the actual file.
- Use the resolved file's directory for `.apc/config.json`, custom command execution, project-managed folders, and config-relative paths.

## Working directory substitution

APC replaces every exact `{{cwd}}` occurrence in TOML string values with the absolute working directory from which you ran `apc`, including when you select a config in another directory with `--config`. Substitution applies to array elements and map values. Table names, keys, and custom command argument labels keep their literal spelling.

APC expands the values before runtime validation and expands each occurrence once. For example, `volumes = ["{{cwd}}:/workdir"]` binds your working directory to `/workdir` in a service or client container. Relative paths such as `./data` still resolve from the config directory. The JSON export preserves the literal `{{cwd}}` placeholder.

## Environment references

Use `{{env.<name>.<key>}}` to reuse an environment value assigned in a service or client. For example, with `environment = ["ORACLE_PWD=oracle"]` in `[services.db]`, another container can set `environment = ["ORACLE_PWD={{env.db.ORACLE_PWD}}"]`. The service and client names share one namespace, so a reference uses just the name. Names and keys are case-sensitive. Use the exact placeholder syntax without whitespace. A key can contain dots, as in `{{env.db.APP.MODE}}`.

APC splits explicit assignments at the first `=` and keeps empty values. It ignores leading spaces and tabs in variable names when indexing assignments. If a key has multiple explicit assignments, the last one supplies the reference value. Bare entries such as `NAME` and `PREFIX*` still go to Podman in their original order with the rest of the environment. APC builds reference values from the config file, without reading the host or image environment.

Environment references expand before runtime validation in the same TOML string values as `{{cwd}}`. Within an `environment` entry, put the reference after the first `=`. Table names and keys stay literal. References can point forward or chain across multiple services and clients. Text beginning with `{{env.` must form a valid reference. APC fails configuration loading on malformed or missing references and cycles, reporting the affected field without printing the input value. Substitution does not rescan inserted text for placeholders.

Resolved values can appear in diagnostics, dashboard details, inspection JSON, and workload output. See the [local development safety rules](implementation.md#safety).

## Schema version 1

This table is the v1 field inventory. Services, clients, downloads, and certificates use tables keyed by name. For example, `[services.db]` defines the service named `db`. Custom commands use an array of tables with one `[[commands]]` entry per command. Fields outside this inventory are rejected.

| TOML path | Type / shape | Required | Meaning and constraints |
| --- | --- | --- | --- |
| `version` | Integer | Yes | Must be `1`. |
| `[pod]` | Table | Yes | Settings for the single project pod. |
| `pod.name` | String | Yes | Pod name; used as the prefix for managed container names. Must match `^[a-z0-9_-]+$` and must not be `infra`. |
| `pod.labels` | String-to-string map | No | Pod labels. `managed_by`, `apc.project_id`, `apc.role`, and `apc.name` are reserved. |
| `[services.<name>]` | Table | One or more | Long-lived service container definition. Its unique, case-sensitive name must match `^[a-z]+[a-z0-9]*$` and have at most 60 characters. The name `infra` is reserved. |
| `services.<name>.image` | String | Yes | Container image reference interpreted by Podman. |
| `services.<name>.command` | Array of strings | No | Executable and arguments, as shown in the example. |
| `services.<name>.environment` | Array of strings | No | Environment entries interpreted by Podman. Explicit `NAME=value` assignments are available to [environment references](#environment-references). |
| `services.<name>.ports` | Array of strings | No | Podman port mappings using `[hostIP:][hostPort:]containerPort[/protocol]`, for example `127.0.0.1:8080:80`. Host ports must be unique across all services and clients. |
| `services.<name>.volumes` | Array of strings | No | Volume/bind mount specifications. Sources starting with `/`, `.` or `..` are host paths; other sources are named volumes. Relative host paths resolve from the config directory. |
| `[clients.<name>]` | Table | Optional | On-demand container definition; `<name>` is its unique, case-sensitive client name, must match `^[a-z]+[a-z0-9]*$` and have at most 60 characters. The name `infra` is reserved. Uses the same fields as a service unless otherwise specified. |
| `clients.<name>.image` | String | Yes | Container image reference interpreted by Podman. |
| `clients.<name>` other fields | Same as `services.<name>` | No | Service-like configuration. |
| `[downloads.<name>]` | Table | Optional | Download definition; `<name>` is its unique download name. |
| `downloads.<name>.source` | String | Yes | HTTP or HTTPS URL with a hostname or IP address, or a local path. Resolve relative paths from the config directory. Reject unsupported URL schemes. |
| `downloads.<name>.target` | String | Yes | Download destination, resolved relative to the config directory. |
| `downloads.<name>.extract_to` | String | No | Optional archive extraction destination, resolved relative to the config directory. |
| `downloads.<name>.fetch_always` | Boolean | No; defaults to `false` | When `true`, every `apc pull` fetches the source and extracts it when `extract_to` is set, replacing existing outputs subject to the [download path safety rules](implementation.md#downloads-and-pull). |
| `[certificates.<service-name>]` | Table | Optional | Leaf certificate definition keyed by an existing service name; only services with an entry receive a leaf certificate. See [implementation requirements](implementation.md#certificates). |
| `certificates.<service-name>.san` | Array of strings | No; default includes `localhost`, `127.0.0.1`, `::1`, and service name | Additional subject alternative names. Use plain DNS hostnames or bare IPv4 or IPv6 addresses. |
| `certificates.<service-name>.cert_path` | String | No; defaults to `certificates/leaf-<service-name>.crt` | Leaf certificate output path, relative to the config directory when not absolute. |
| `certificates.<service-name>.key_path` | String | No; defaults to `certificates/leaf-<service-name>.key` | Leaf private-key output path, relative to the config directory when not absolute. |
| `certificates.<service-name>.key_algorithm` | String | No; default `ecdsa` | Either `ecdsa` (P-256) or `rsa` (3072 bits). Changing the algorithm reissues the leaf on the next `apc certificates` run. |
| `[[commands]]` | Array of tables | Optional | User-defined top-level `apc` commands. |
| `commands[].name` | String | Yes | CLI command name. Supports [environment references](#environment-references). The expanded name must be unique, match `^[a-z0-9]+[a-z0-9_-]+$`, and differ from every [reserved command name](cli-contract.md#reserved-command-names). |
| `commands[].command` | Array of strings | Yes | For host and Service commands, the executable followed by its arguments. For Client commands, the image command, which is passed as arguments to the image's entrypoint when it has one. The first entry must be nonempty. |
| `commands[].description` | String | No | Help text for the command. May span multiple lines and supports environment references. |
| `commands[].arguments` | Array of strings | No | Argument labels for help and minimum argument count. Use `<label>` for required positions and `[label]` for optional positions. Omit the field or use an empty array for generic usage with no minimum. |
| `commands[].service` | String | No | Run inside this configured service. Mutually exclusive with `client`. |
| `commands[].client` | String | No | Run using this configured client. Mutually exclusive with `service`. |

Example:

Create the required host bind-mount sources before starting the affected containers. `apc pull` can create `./apex`, which is also the extraction destination, before the containers are started.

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
environment = [ "ORACLE_PWD=oracle", "USER_NAME=system" ]
volumes = [
    "apex-playground-db-data:/opt/oracle/oradata",
    "..:/workdir",
    "./services/db/startup:/opt/oracle/scripts/startup" ]
image = "container-registry.oracle.com/database/free:latest"

# Oracle REST Data Services (ORDS): https://www.oracle.com/database/technologies/appdev/rest.html
# https://localhost:8080
[services.ords]
ports = [ "8080:8080", "8443:8443" ]
environment = [
    "DBHOST=localhost",
    "DBPORT=1521",
    "DBSERVICENAME=freepdb1",
    "ORACLE_PWD={{env.db.ORACLE_PWD}}",
    "ORACLE_USER_PWD=oracle",
    "APEX_PWD=apex",
    "DEBUG=false",
    "FORCE_SECURE=true" ]
volumes = [
    "./services/ords:/etc/ords/config",
    "./apex-latest/apex:/opt/oracle/apex" ]
image = "container-registry.oracle.com/database/ords:latest"

# MailDev: https://github.com/maildev/maildev
# http://localhost:1080
[services.maildev]
ports = [ "1080:1080", "1025:1025" ]
image = "docker.io/maildev/maildev:latest"

# GLAuth: https://github.com/glauth/glauth
# http://localhost:1081
[services.glauth]
ports = [ "1081:1081", "1389:1389" ]
volumes = [ "./services/glauth:/app/config" ]
image = "docker.io/glauth/glauth:latest"

# Dex: https://github.com/dexidp/dex
# https://localhost:1082/dex
# https://localhost:1082/dex/.well-known/openid-configuration
[services.dex]
ports = [ "1082:1082" ]
volumes = [ "./services/dex:/dex" ]
image = "ghcr.io/dexidp/dex:latest"
command = [ "dex", "serve", "/dex/config.yaml" ]

# Oracle SQLcl: https://www.oracle.com/database/sqldeveloper/technologies/sqlcl/
[clients.sqlcl]
volumes = [ "{{cwd}}:/workdir" ]
image = "container-registry.oracle.com/database/sqlcl:latest"

# Oracle APEX: https://www.oracle.com/tools/downloads/apex-downloads/
[downloads.apex]
source = "https://download.oracle.com/otn_software/apex/apex-latest.zip"
target = "downloads/apex-latest.zip"
extract_to = "apex-latest"

# Root certificates in Mozilla’s root store with the websites (TLS/SSL) trust bit enabled. Common CA Database: https://www.ccadb.org/resources[downloads.roots]
[downloads.roots]
source = "https://ccadb.my.salesforce-sites.com/mozilla/IncludedRootsPEMTxt?TrustBitsInclude=Websites"
target = "certificates/trusted-root-certificates.txt"

[certificates.ords]
san = [ "localhost", "ords.localhost" ]
cert_path = "services/ords/ssl/cert.crt"
key_path = "services/ords/ssl/key.key"
key_algorithm = "rsa"

[certificates.dex]
san = [ "localhost", "dex.localhost" ]
cert_path = "services/dex/tls.crt"
key_path = "services/dex/tls.key"

[[commands]]
name = "sql-{{env.db.USER_NAME}}"
command = [
    "{{env.db.USER_NAME}}/{{env.db.ORACLE_PWD}}@//{{env.ords.DBHOST}}:{{env.ords.DBPORT}}/{{env.ords.DBSERVICENAME}}" ]
client = "sqlcl"
description = """
Open Oracle SQLcl as {{env.db.USER_NAME}}.
"""

[[commands]]
name = "sqlplus"
command = ["sqlplus", "-S"]
service = "db"

[[commands]]
name = "pdb-create"
description = "Create a PDB"
command = ["./scripts/pdb-create.sh"]
arguments = ["<PDB name>", "[open mode]"]
```

## ORDS standalone HTTPS

The example selects `key_algorithm = "rsa"` because ORDS 26.3.2 rejects
ECDSA leaf keys with `The provided key is not RSA or PKCS8 encoded`. Run
`apc certificates` to issue the RSA leaf and its unencrypted PKCS#8 PEM key using
the project CA. ORDS 26.3.2 served HTTPS with these APC-generated files.
To trust the Project CA certificate, follow the [local HTTPS trust guide](certificate-trust.md).

With the example's `./services/ords:/etc/ords/config` mount, set these entries
in `services/ords/global/settings.xml` inside the existing `<properties>`
element. [ORDS standalone settings](https://docs.oracle.com/en/database/oracle/oracle-rest-data-services/26.3/ordig/deploying-and-monitoring-oracle-rest-data-services.html)

```xml
<entry key="standalone.https.cert">/etc/ords/config/ssl/cert.crt</entry>
<entry key="standalone.https.cert.key">/etc/ords/config/ssl/key.key</entry>
<entry key="standalone.https.port">8443</entry>
```

Ensure the ORDS process can read the certificate and key while keeping the
key private and out of version control. Restart the Service with
`apc restart ords` after updating its settings or refreshing its leaf.

## Validation and invariants

- Validate TOML and schema before any Podman call. Reject unknown keys/fields with precise errors, including line information where available.
- Identify the failing configuration stage and file when available, with the field or line where it can be determined. Report parsing and shape errors without dumping the raw TOML document.
- Match the entire name. Pod names must match `^[a-z0-9_-]+$`. Custom command names must match `^[a-z0-9]+[a-z0-9_-]+$`. Service and client names must match `^[a-z]+[a-z0-9]*$` and may have at most 60 characters.
- TOML table keys provide unique names within each section. Names and references are case-sensitive. Service and client names must also be unique across both sections because they share the managed container-name namespace: both would otherwise produce the same `<pod-name>-<entry-name>` container name. Allowing them to share a key would require role-qualified container names, which are not part of the current naming convention.
- Reserve `infra`: reject it as `pod.name`, a service name, or a client name. The infra container uses this suffix in the managed container naming convention.
- Reject user-supplied `pod.labels.managed_by`, `pod.labels."apc.project_id"`, `pod.labels."apc.role"`, and `pod.labels."apc.name"`; APC reserves these labels for its metadata. The pod selection marker is `managed_by=apc`.
- Expand custom command names before checking their syntax, uniqueness, and collisions with [reserved command names](cli-contract.md#reserved-command-names). Duplicate names report both entry positions. At most one target may be selected, and it must reference a configured service or client.
- In `commands[].arguments`, place required labels before optional labels. Labels must contain nonblank printable text on one line inside matching delimiters. APC treats the text inside the delimiters literally, including spaces, ellipses such as `[multiple...]`, and flags such as `[--flag]`.
- Each certificate entry must reference an existing service.
- Accept only the exact values `ecdsa` and `rsa` for `key_algorithm`.
- Validate port mappings and volume path syntax before execution.
- For service and client images, require a string. For environment entries, require an array of strings. Pass the entries to Podman in order after expanding placeholders.
- Accept HTTP and HTTPS URLs with a hostname or IP address and local paths, including Windows drive paths such as `C:\downloads\file.zip`. Reject unsupported URL schemes rather than treating them as local paths. Check local source existence and readability only when a fetch is needed. Report remote access errors during the fetch.
- Validate configured certificate SANs before execution. Accept DNS hostnames such as `localhost` and `ords.localhost`, and bare IPv4 or IPv6 addresses such as `127.0.0.1` and `::1`. A DNS hostname consists of one or more dot-separated labels. Each label has 1–63 ASCII letters, digits, or hyphens and starts and ends with a letter or digit. The full hostname can be up to 253 characters. Store IP addresses as IP SANs and hostnames as DNS SANs. [X.509 SAN rules](https://www.rfc-editor.org/rfc/rfc5280.html#section-4.2.1.6) · [DNS length limits](https://www.rfc-editor.org/rfc/rfc1035.html#section-3.1)
- Host ports must be unique across all configured services and clients. Reject duplicate host ports during validation, before any Podman call.
- Do not reject duplicate container ports solely on that basis: services and clients share the pod network namespace, and actual bind conflicts depend on running workloads. Report runtime bind failures clearly.
- Combine the port mappings from all configured services and clients and publish the combined list on the pod during pod creation.
- Interpret volume sources starting with `/`, `.` or `..` as host paths and all other sources as named volumes. Resolve relative host paths against the config directory and validate mount syntax during config validation. Before creating or running an affected container, check that its host bind-mount sources exist and fail clearly if they do not. `validate`, `certificates`, and `pull` do not require those sources to exist. Preserve named-volume names. For example, `./apex:/opt/oracle/apex` binds the local `apex` directory, while `oracle-free-data:/opt/oracle/oradata` uses a named volume.
- Check download targets and extraction destinations during the [download workflow](implementation.md#downloads-and-pull). Check for missing certificate outputs when [generating certificates](implementation.md#certificates).
- Reject overlapping download targets, extraction destinations, certificate outputs, the reserved `.apc/` directory and its files, `apc.toml`, and the actual selected configuration file when it has a different name. This includes an extraction destination containing the config directory or another managed output. Compare resolved paths and account for aliases before writing or deleting.
- Do not silently ignore invalid config or mutate the selected configuration file unless a command is explicitly designed to do so.
- Document fields, defaults, validation, and JSON representation. Keep the schema versioned.

## Services and clients

- Services are long-lived containers managed by lifecycle commands.
- Clients use service-like configuration but are not started as long-lived containers by `apc start`.
- A custom command targeting a client creates a new container in the verified project pod for that invocation. Use the first available name in the sequence `<pod-name>-<client-name>`, `<pod-name>-<client-name>-2`, `<pod-name>-<client-name>-3`, and so on. APC attempts to remove the container created for the invocation when it ends, including failure or cancellation. See [Client invocation](implementation.md#client-invocation) for launch and cleanup behavior.
- `apc pull` fetches images for both services and clients.

## Configuration JSON export

Read the selected configuration once for each load. Validate and export from the same snapshot. Publishing `.apc/config.json` under the config directory is the final step before the loader returns validated runtime configuration. Help uses the same loader to discover custom commands.

- Decode TOML with `github.com/pelletier/go-toml/v2` and serialize the parsed data and the generated `env` object using Go's standard-library `encoding/json`.
- Preserve the TOML field names, values, and structure, including `version = 1` as JSON `"version": 1`. Do not introduce a separate export version or metadata wrapper.
- Export custom commands as a `commands` array in declaration order. Preserve the configured `name`, `command`, `description`, and `arguments` values, including placeholders, line breaks, and argument label order. Omit optional fields when the TOML omits them and preserve an explicit `arguments = []` as an empty JSON array.
- Add a top-level `env` object keyed by service or client name. Each entry maps explicitly assigned environment keys to resolved strings, including substitutions for `{{cwd}}` and environment references. A service or client with no explicit assignments has an empty object. Define the assignments in `environment` arrays in TOML. `env` is generated during loading.
- Represent `services`, `clients`, `downloads`, and `certificates` as JSON objects keyed by their TOML table keys. Each key identifies its entry.
- Keep ports, volumes, and paths as configured strings, including relative paths. Do not normalize values, resolve paths, or insert runtime defaults into the export. Absent fields remain absent; explicitly empty arrays and tables remain empty JSON arrays and objects. Preserve array order; JSON object key order is not part of the contract.
- Preserve the original `environment` arrays, including their literal placeholders. Export their original strings and the resolved values under `env` without redaction. Use ordinary generated-file permissions subject to the platform's normal file-creation rules; no special secret-specific permission policy is required.
- Reject the load before writing if the export destination refers to the same file as the selected source, including through a file alias.
- Write to a temporary file and publish it atomically. Preserve an existing export if validation or publication fails. When loads publish concurrently, the last successful publication determines the complete JSON document on disk.
- When the managed directory has yet to be created, APC checks its filesystem identity after creating it and before publishing the export. A rejected path overlap at this stage can leave an empty `.apc/` directory.
- Ignore the entire APC-managed `.apc/` directory in git. Edit the TOML to change configuration.
- Developers may explicitly configure a volume mount for `.apc/config.json` or its containing directory if containers need it. APC does not automatically mount the export.
- Unit tests cover structure and atomic-write behavior.

## Help and configuration errors

- When loading succeeds, help includes configured custom commands after `.apc/config.json` is published.
- If discovery, reading, parsing, validation, or JSON export fails, help still shows all built-in commands and exits successfully. Report the error on stderr and explain that custom commands cannot be listed. Commands requiring configuration fail without running on the same errors.
- Version output bypasses configuration loading and local state.
